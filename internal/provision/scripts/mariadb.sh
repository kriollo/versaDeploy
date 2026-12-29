# An existing MySQL or MariaDB server is used as is: config untouched, no restart.
# Installing mariadb-server over MySQL would replace it.
if package_installed mysql-server || { command -v mysqld >/dev/null && ! command -v mariadbd >/dev/null; }; then
    unit=mysql
    ok "MySQL already installed ($(mysql --version | sed 's/^mysql *//')) — using it, config untouched"
elif command -v mariadbd >/dev/null 2>&1 || package_installed mariadb-server; then
    unit=mariadb
    ok "MariaDB already installed — config untouched"
    if [ -n "${MARIADB_VERSION:-}" ] && ! mysql --version | grep -qF " ${MARIADB_VERSION}." && ! mysql --version | grep -qF "from ${MARIADB_VERSION}."; then
        warn "mariadb_version ${MARIADB_VERSION} not applied to the installed $(mysql --version | grep -oE '[0-9]+\.[0-9]+\.[0-9]+-MariaDB' | head -1) (changing it is a manual upgrade)"
    fi
else
    unit=mariadb
    my_pkg=mariadb-server
    if [ -n "${MARIADB_VERSION:-}" ] && [ "$PKG_MGR" = apt ]; then
        info "Adding deb.mariadb.org for MariaDB ${MARIADB_VERSION}..."
        pkg_install curl ca-certificates
        curl -fsSL https://mariadb.org/mariadb_release_signing_key.pgp -o /usr/share/keyrings/mariadb.asc
        echo "deb [signed-by=/usr/share/keyrings/mariadb.asc] https://deb.mariadb.org/${MARIADB_VERSION}/${OS_ID} ${OS_CODENAME} main" > /etc/apt/sources.list.d/versa-mariadb.list
        # a version it doesn't have must not leave apt broken
        command apt-get update -qq || { rm -f /etc/apt/sources.list.d/versa-mariadb.list; die "MariaDB ${MARIADB_VERSION} is not available for ${OS_ID} ${OS_CODENAME}"; }
        # the distro's package may be newer than the version asked for
        printf 'Package: *\nPin: origin deb.mariadb.org\nPin-Priority: 900\n' > /etc/apt/preferences.d/versa-mariadb
        apt-cache policy mariadb-server | grep -E "Candidate: ([0-9]+:)?${MARIADB_VERSION//./\\.}\." >/dev/null || die "apt would not install MariaDB ${MARIADB_VERSION}: check apt-cache policy mariadb-server"
    elif [ -n "${MARIADB_VERSION:-}" ] && [ "$(dnf_candidate mariadb-server | cut -d. -f1,2)" != "$MARIADB_VERSION" ]; then
        if dnf module enable -y -q "mariadb:${MARIADB_VERSION}" >/dev/null 2>&1 && [ "$(dnf_candidate mariadb-server | cut -d. -f1,2)" = "$MARIADB_VERSION" ]; then
            :
        elif pkg_available "mariadb${MARIADB_VERSION}-server"; then
            my_pkg="mariadb${MARIADB_VERSION}-server"
        else
            die "MariaDB ${MARIADB_VERSION} is not in this server's repositories: $(dnf module list -q mariadb 2>/dev/null | awk '$1=="mariadb" {print $2}' | sort -u | tr '\n' ' ')"
        fi
    fi
    pkg_install "$my_pkg"
    if [ -d /etc/mysql/mariadb.conf.d ]; then
        cnf=/etc/mysql/mariadb.conf.d/99-versadeploy.cnf
    else
        mkdir -p /etc/my.cnf.d
        cnf=/etc/my.cnf.d/99-versadeploy.cnf
    fi
    cat > "$cnf" <<MYCNF
# Generado por versaDeploy — solo conexiones locales, memoria según el servidor
[mysqld]
bind-address = 127.0.0.1
character-set-server = utf8mb4
collation-server = utf8mb4_unicode_ci
innodb_buffer_pool_size = ${SIZE_INNODB}M
innodb_log_file_size = ${SIZE_INNODB_LOG}M
max_connections = $((SIZE_DB_CONNS > 151 ? SIZE_DB_CONNS : 151))
MYCNF
    systemctl enable mariadb >/dev/null 2>&1
    systemctl restart mariadb
    ok "MariaDB installed (127.0.0.1, utf8mb4, InnoDB ${SIZE_INNODB} MB)"
fi
service_active "$unit" || die "$unit is not running — journalctl -u $unit -n 30"

# The password reaches the client through stdin (printf is a builtin), never argv,
# so other local users can't read it from the process list. The SET pins the
# escaping mode pass_sql assumes.
pass_sql="${DB_PASS//\\/\\\\}"
pass_sql="${pass_sql//\'/\\\'}"
mysqlc() { mysql --protocol=socket -u root "$@"; }
mysqlc -e "CREATE DATABASE IF NOT EXISTS \`${DB_NAME}\` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"
if [ "$(mysqlc -N -e "SELECT COUNT(*) FROM mysql.user WHERE user='${DB_USER}' AND host='localhost'")" != 0 ]; then
    if [ "${RESET_DB_PASSWORD:-false}" = true ]; then
        printf '%s\n' "SET SESSION sql_mode=REPLACE(@@sql_mode,'NO_BACKSLASH_ESCAPES',''); ALTER USER '${DB_USER}'@'localhost' IDENTIFIED BY '${pass_sql}';" | mysqlc
        warn "DB user ${DB_USER}: password CHANGED (explicit reset) — update the app's .env"
    else
        ok "DB user ${DB_USER} exists — password kept (reset it explicitly from the Services view)"
    fi
else
    [ -n "$DB_PASS" ] || die "db_password is required to create ${DB_USER}"
    printf '%s\n' "SET SESSION sql_mode=REPLACE(@@sql_mode,'NO_BACKSLASH_ESCAPES',''); CREATE USER '${DB_USER}'@'localhost' IDENTIFIED BY '${pass_sql}';" | mysqlc
    ok "DB user ${DB_USER} created"
fi
mysqlc -e "GRANT ALL PRIVILEGES ON \`${DB_NAME}\`.* TO '${DB_USER}'@'localhost'; FLUSH PRIVILEGES;"
ok "${unit} ready — ${DB_NAME} / ${DB_USER} @ localhost:3306"
