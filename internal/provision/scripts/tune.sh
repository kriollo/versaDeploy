# provision.tuning on a server in use: only this project's files and role, unless
# server_wide says otherwise. Nothing restarts unless named in --restart.
wants_restart() { case " ${TUNE_RESTART:-} " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }

if [ -f Caddyfile ]; then
    cfg="/etc/frankenphp/${PROJECT_NAME}.Caddyfile"
    /usr/local/bin/frankenphp validate --config Caddyfile --adapter caddyfile >/dev/null 2>&1 \
        || die "invalid FrankenPHP config: $(/usr/local/bin/frankenphp validate --config Caddyfile --adapter caddyfile 2>&1 | tail -1)"
    if ! cmp -s Caddyfile "$cfg"; then
        install -m 644 Caddyfile "$cfg"
        if wants_restart "$APP_SERVICE"; then
            systemctl restart "$APP_SERVICE" && ok "${APP_SERVICE} restarted with the new threads"
        else
            warn "FrankenPHP config updated: applies on the next restart (versa tune --apply --restart ${APP_SERVICE})"
        fi
    else
        ok "FrankenPHP config already up to date"
        if wants_restart "$APP_SERVICE"; then systemctl restart "$APP_SERVICE" && ok "${APP_SERVICE} restarted"; fi
    fi
fi

[ -z "${WEB_SERVER:-}" ] || install_site_config

case "${DATABASE:-}" in
postgres)
    if service_active postgresql; then
        sudo -u postgres psql -v ON_ERROR_STOP=1 -q \
            -c "ALTER ROLE ${DB_USER} SET idle_in_transaction_session_timeout = '60s'" \
            -c "ALTER ROLE ${DB_USER} SET log_min_duration_statement = '500ms'"
        ok "PostgreSQL role ${DB_USER}: limits apply to new connections"
        if [ "${TUNE_SERVER_WIDE:-false}" = true ]; then
            sudo -u postgres psql -v ON_ERROR_STOP=1 -q \
                -c "ALTER SYSTEM SET shared_buffers = '${TUNE_PG_SHARED}MB'" \
                -c "ALTER SYSTEM SET effective_cache_size = '${TUNE_PG_CACHE}MB'" \
                -c "ALTER SYSTEM SET maintenance_work_mem = '${TUNE_PG_MAINT}MB'" \
                -c "ALTER SYSTEM SET work_mem = '${TUNE_PG_WORK}MB'" \
                -c "ALTER SYSTEM SET random_page_cost = 1.1" \
                -c "ALTER SYSTEM SET effective_io_concurrency = 200" \
                -c "SELECT pg_reload_conf()" >/dev/null
            # only raised: another app may need the connections it has
            if [ "$(sudo -u postgres psql -tAc 'SHOW max_connections')" -lt "$TUNE_DB_CONNS" ]; then
                sudo -u postgres psql -v ON_ERROR_STOP=1 -q -c "ALTER SYSTEM SET max_connections = ${TUNE_DB_CONNS}" -c "SELECT pg_reload_conf()" >/dev/null
            fi
            sleep 1
            if [ -n "$(sudo -u postgres psql -tAc "SELECT name FROM pg_settings WHERE pending_restart")" ]; then
                if wants_restart postgresql; then
                    systemctl restart postgresql && ok "PostgreSQL restarted"
                else
                    warn "shared_buffers and max_connections apply on the next restart (versa tune --apply --restart postgresql)"
                fi
            fi
        fi
    fi
    ;;
mariadb)
    if [ "${TUNE_SERVER_WIDE:-false}" = true ]; then
        cnf=""
        # MariaDB on Debian, MySQL on Debian/Ubuntu, RHEL
        for d in /etc/mysql/mariadb.conf.d /etc/mysql/mysql.conf.d /etc/my.cnf.d; do
            [ -d "$d" ] && { cnf="$d/99-versa-tuning.cnf"; break; }
        done
        [ -n "$cnf" ] || die "no MariaDB/MySQL config directory found"
        db_unit=mariadb; service_active mariadb || { service_active mysql && db_unit=mysql; } || db_unit=mysqld
        # only raised: another app may need the connections it has
        conns="$(mysql --protocol=socket -u root -N -e 'SELECT @@max_connections')" || die "MariaDB/MySQL doesn't answer: is it running?"
        [ "${conns:-0}" -ge "$TUNE_DB_CONNS" ] || conns="$TUNE_DB_CONNS"
        printf '# Generado por versaDeploy (provision.tuning)\n[mysqld]\ninnodb_buffer_pool_size = %sM\nmax_connections = %s\n' "$TUNE_INNODB" "$conns" > "$cnf"
        mysql --protocol=socket -u root -e "SET GLOBAL max_connections = ${conns}"
        if mysql --protocol=socket -u root -e "SET GLOBAL innodb_buffer_pool_size = ${TUNE_INNODB} * 1024 * 1024" 2>/dev/null; then
            ok "InnoDB buffer pool: ${TUNE_INNODB} MB"
        else
            warn "InnoDB buffer pool applies on the next restart"
        fi
        if wants_restart mariadb; then systemctl restart "$db_unit" && ok "${db_unit} restarted"; fi
    fi
    ;;
esac
