pg_fresh=1
if compgen -G "/usr/lib/postgresql/*/bin/postgres" >/dev/null || compgen -G "/usr/pgsql-*/bin/postgres" >/dev/null || command -v postgres >/dev/null 2>&1; then pg_fresh=""; fi
if [ -z "$pg_fresh" ]; then
    cur="$(psql --version 2>/dev/null | awk '{print $3}' | cut -d. -f1)"
    if [ -n "${POSTGRES_VERSION:-}" ] && [ "$cur" != "$POSTGRES_VERSION" ]; then
        warn "PostgreSQL ${cur} is already installed: postgres_version ${POSTGRES_VERSION} not applied (changing it needs a dump and a restore)"
    fi
    if [ "$PKG_MGR" != apt ] && package_installed postgresql-server; then pkg_install postgresql-contrib; fi
elif [ "$PKG_MGR" = apt ]; then
    if [ -z "${POSTGRES_VERSION:-}" ]; then
        apt_install postgresql postgresql-contrib
    else
        if ! pkg_available "postgresql-${POSTGRES_VERSION}"; then
            info "Adding apt.postgresql.org for PostgreSQL ${POSTGRES_VERSION}..."
            pkg_install curl ca-certificates
            curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc -o /usr/share/keyrings/pgdg.asc
            echo "deb [signed-by=/usr/share/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt ${OS_CODENAME}-pgdg main" > /etc/apt/sources.list.d/pgdg.list
            # a release it doesn't have must not leave apt broken
            command apt-get update -qq || { rm -f /etc/apt/sources.list.d/pgdg.list; die "apt.postgresql.org has no packages for ${OS_ID} ${OS_CODENAME}"; }
        fi
        pkg_available "postgresql-${POSTGRES_VERSION}" || die "PostgreSQL ${POSTGRES_VERSION} is not available for ${OS_ID} ${OS_CODENAME}"
        apt_install "postgresql-${POSTGRES_VERSION}" "postgresql-client-${POSTGRES_VERSION}"
    fi
else
    pg_pkg=postgresql
    if [ -n "${POSTGRES_VERSION:-}" ] && [ "$(dnf_candidate postgresql-server | cut -d. -f1)" != "$POSTGRES_VERSION" ]; then
        # RHEL 8/9: a module stream; RHEL 10: a package per version
        if dnf module enable -y -q "postgresql:${POSTGRES_VERSION}" >/dev/null 2>&1 && [ "$(dnf_candidate postgresql-server | cut -d. -f1)" = "$POSTGRES_VERSION" ]; then
            :
        elif pkg_available "postgresql${POSTGRES_VERSION}-server"; then
            pg_pkg="postgresql${POSTGRES_VERSION}"
        else
            die "PostgreSQL ${POSTGRES_VERSION} is not in this server's repositories: $(dnf module list -q postgresql 2>/dev/null | awk '$1=="postgresql" {print $2}' | sort -u | tr '\n' ' ')"
        fi
    fi
    pkg_install "${pg_pkg}-server" "$pg_pkg" "${pg_pkg}-contrib"
    postgresql-setup --initdb >/dev/null 2>&1 || true
fi
if [ -n "$pg_fresh" ]; then
    systemctl enable postgresql >/dev/null 2>&1
    systemctl start postgresql
fi
service_active postgresql || die "PostgreSQL is not running — journalctl -u postgresql -n 30"
pg_major="$(psql --version | awk '{print $3}' | cut -d. -f1)"
if [ -d "/etc/postgresql" ]; then pg_dir="/etc/postgresql/${pg_major}/main"; else pg_dir="/var/lib/pgsql/data"; fi

if [ -n "$pg_fresh" ] && [ -f "$pg_dir/postgresql.conf" ]; then
    # tuning only on a server installed by this run; an existing one keeps its settings
    # (ALTER SYSTEM, like versa tune: it goes to postgresql.auto.conf). The planner's costs
    # are an SSD's: the defaults are a spinning disk's and avoid indexes.
    # ponytail: assumes SSD, as every VPS; on a spinning disk reset random_page_cost
    (cd / && sudo -u postgres psql -v ON_ERROR_STOP=1 -q \
        -c "ALTER SYSTEM SET shared_buffers = '${SIZE_PG_SHARED}MB'" \
        -c "ALTER SYSTEM SET effective_cache_size = '${SIZE_PG_CACHE}MB'" \
        -c "ALTER SYSTEM SET maintenance_work_mem = '${SIZE_PG_MAINT}MB'" \
        -c "ALTER SYSTEM SET work_mem = '${SIZE_PG_WORK}MB'" \
        -c "ALTER SYSTEM SET max_connections = ${SIZE_DB_CONNS}" \
        -c "ALTER SYSTEM SET random_page_cost = 1.1" \
        -c "ALTER SYSTEM SET effective_io_concurrency = 200")
    if grep -q "^#*password_encryption" "$pg_dir/postgresql.conf"; then
        sed -i "s|^#*password_encryption\s*=.*|password_encryption = scram-sha-256|" "$pg_dir/postgresql.conf"
    else
        echo "password_encryption = scram-sha-256" >> "$pg_dir/postgresql.conf"
    fi
    systemctl restart postgresql
    ok "PostgreSQL ${pg_major} installed and tuned (shared_buffers=${SIZE_PG_SHARED}MB, max_connections=${SIZE_DB_CONNS}, scram-sha-256)"
else
    ok "PostgreSQL ${pg_major} already installed — postgresql.conf untouched, no restart"
fi

# The password reaches the client through stdin (printf is a builtin), never argv,
# so other local users can't read it from the process list. The SET pins the
# escaping mode pass_sql assumes.
pass_sql="${DB_PASS//\'/\'\'}"
psqlc() { sudo -u postgres psql -v ON_ERROR_STOP=1 -q "$@"; }
if [ "$(sudo -u postgres psql -tAc "SELECT 1 FROM pg_roles WHERE rolname='${DB_USER}'")" = 1 ]; then
    if [ "${RESET_DB_PASSWORD:-false}" = true ]; then
        printf '%s\n' "SET standard_conforming_strings = on; ALTER USER ${DB_USER} WITH ENCRYPTED PASSWORD '${pass_sql}';" | psqlc
        warn "DB user ${DB_USER}: password CHANGED (explicit reset) — update the app's .env"
    else
        ok "DB user ${DB_USER} exists — password kept (reset it explicitly from the Services view)"
    fi
else
    [ -n "$DB_PASS" ] || die "db_password is required to create ${DB_USER}"
    printf '%s\n' "SET standard_conforming_strings = on; CREATE USER ${DB_USER} WITH ENCRYPTED PASSWORD '${pass_sql}';" | psqlc
    ok "DB user ${DB_USER} created"
fi
if [ "$(sudo -u postgres psql -tAc "SELECT 1 FROM pg_database WHERE datname='${DB_NAME}'")" = 1 ]; then
    ok "Database ${DB_NAME} exists — left as is"
else
    psqlc -c "CREATE DATABASE ${DB_NAME} OWNER ${DB_USER} ENCODING 'UTF8';"
    ok "Database ${DB_NAME} created"
fi
psqlc -c "GRANT ALL PRIVILEGES ON DATABASE ${DB_NAME} TO ${DB_USER};"
psqlc -d "$DB_NAME" -c "GRANT ALL ON SCHEMA public TO ${DB_USER};"
psqlc -d "$DB_NAME" -c "ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT ALL ON TABLES TO ${DB_USER};"
ok "Privileges ensured for ${DB_USER} on ${DB_NAME}"

# provision.pg_extensions: created by postgres (the app's user may not create untrusted ones)
for ext in ${PG_EXTENSIONS:-}; do
    if [ "$ext" = vector ] && ! sudo -u postgres psql -tAc "SELECT 1 FROM pg_available_extensions WHERE name='vector'" | grep -q 1; then
        if [ "$PKG_MGR" = apt ]; then
            apt_install "postgresql-${pg_major}-pgvector" || warn "postgresql-${pg_major}-pgvector not in the repos (add apt.postgresql.org)"
        else
            pkg_install "pgvector_${pg_major}" || pkg_install pgvector || warn "pgvector package not found (PGDG repo)"
        fi
    fi
    if psqlc -d "$DB_NAME" -c "CREATE EXTENSION IF NOT EXISTS \"${ext}\";"; then
        ok "Extension ${ext} ready in ${DB_NAME}"
    else
        warn "Extension ${ext} could not be created in ${DB_NAME}"
    fi
done

hba="$pg_dir/pg_hba.conf"
if [ -f "$hba" ] && ! grep -q "^host\s\+${DB_NAME}\s\+${DB_USER}\s" "$hba"; then
    # same method the server hashes passwords with (an md5 server rejects scram rules)
    method="$(sudo -u postgres psql -tAc 'SHOW password_encryption' | tr -d ' ')"
    [ "$method" = md5 ] || method=scram-sha-256
    rule="host    ${DB_NAME}    ${DB_USER}    127.0.0.1/32    ${method}"
    if grep -q "^# IPv4 local connections:" "$hba"; then
        sed -i "/^# IPv4 local connections:/i # versaDeploy — ${PROJECT_NAME}\n${rule}" "$hba"
    else
        printf '\n# versaDeploy — %s\n%s\n' "$PROJECT_NAME" "$rule" >> "$hba"
    fi
    # pg_hba.conf only needs a reload: open connections stay up
    systemctl reload postgresql
    ok "pg_hba.conf: ${method} rule for ${DB_USER}@${DB_NAME} (reloaded)"
fi
ok "PostgreSQL ready — ${DB_NAME} / ${DB_USER} @ 127.0.0.1:5432"
