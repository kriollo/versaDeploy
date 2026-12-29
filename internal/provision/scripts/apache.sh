[ "$PKG_MGR" = apt ] || die "Apache is installed only on Debian/Ubuntu: use nginx (web_server: nginx) on this server"
# Never install an alternative web server: both want ports 80/443
if package_installed nginx || package_installed nginx-core; then
    die "Nginx is already installed — Apache not installed. Use the Nginx step (web_server: nginx)"
fi
package_installed apache2 || WEB_FRESH=1
apt_install apache2
if [ -n "${WEB_FRESH:-}" ]; then ok "Apache2 installed"; else ok "Apache2 already installed — global config untouched"; fi

# Modules the vhost needs; enabling one is additive and the vhost reload loads it
enabled=""
for mod in ssl rewrite headers expires deflate proxy proxy_fcgi proxy_http proxy_wstunnel http2 setenvif; do
    if [ ! -e "/etc/apache2/mods-enabled/${mod}.load" ]; then
        a2enmod "$mod" >/dev/null 2>&1 && enabled="$enabled $mod" || warn "Could not enable module $mod"
    fi
done
[ -n "$enabled" ] && ok "Apache2 modules enabled:$enabled"

if [ -n "${WEB_FRESH:-}" ]; then
    # workers for the server's CPUs, with mpm_event only (the package's default): a thread
    # is cheap there, PHP runs in its own pool
    if [ -e /etc/apache2/mods-enabled/mpm_event.load ]; then
        cat > /etc/apache2/conf-available/versa-mpm.conf <<MPM_EOF
# Generado por versaDeploy — según las CPU del servidor
ServerLimit $((SIZE_APACHE_WORKERS / 25))
ThreadsPerChild 25
MaxRequestWorkers ${SIZE_APACHE_WORKERS}
MaxConnectionsPerChild 10000
MPM_EOF
        a2enconf versa-mpm >/dev/null
    fi
    systemctl enable apache2 >/dev/null 2>&1
    # restart: a reload can't change ServerLimit, and the package already started it
    systemctl restart apache2
fi
install_site_config
service_active apache2 || die "apache2 is not running — journalctl -u apache2 -n 30"
ok "Apache2 running"
