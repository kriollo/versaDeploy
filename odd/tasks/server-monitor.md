# Server hardening, `versa doctor` and the optional monitor (1.24.0)
Branch `release/1.24.0`, commits per task, no push or tag. Tests: `go test ./...`; E2E: `go test -tags e2e -run TestMonitor ./test/e2e/`.

## Specs
- S1 "Swap y ajustes del sistema, para que un VPS chico no se quede sin memoria." → `provision.swap: auto|2G`
- S2 "Actualizaciones de seguridad automáticas." → `provision.auto_updates`
- S3 "Elegir la versión de PostgreSQL y MariaDB; hoy se instala la de la distro." → `provision.postgres_version`, `provision.mariadb_version`
- S4 "`versa doctor`: revisar un servidor ya instalado (memoria, certificados, respaldos, disco) y proponer arreglos."
- S5 "Alertas de disco lleno, servicio caído o respaldo fallido, con las notificaciones que ya existen." → `provision.alerts`
- S6 "Seguridad de SSH: entrar solo con llave." → `provision.ssh_hardening`
- S7 "crear un demon que se pueda instalar si se quiere, para poder monitorear el server directamente habilitando una url y un puerto, por ejemplo el 9000, con clave claramente, que al entrar muestre un dashboard con graficos, listado de vulnerabilidades que podemos tener con los paquetes instalados y muchas cosas más" / "sólo a pedido" → `provision.monitor`
- S8 (assumption) Everything is opt-in; the web process is unprivileged and HTTPS only; it can be removed. Read-only unless S10 is on.
- S9 "hay que darle más identidad al dashboard de versaDeploy, colores, nombre, favicon, etc..."
- S10 "más herramientas onda webmin donde pueda instalar o reiniciar el servidor" → `provision.monitor.manage`
- S11 "la posibilidad de enviar correo en caso de que salte alguna alerta ya sea por seguridad o que se sature algo del servidor (disco-ram-cpu-etc)" → `notifications.email`
- S12 "la posibilidad de abrir algun proyecto instalado por versa y mirar los archivos, editar, casi lo mismo que hace versaDeploy en su UI"

## Tasks
- T1 S1 S2 S3 S6: provision steps system, updates, ssh_hardening and DB versions — inline
- T2 S4: `internal/monitor` probe + checks, `versa doctor` — inline
- T3 S5 S7: collector, vulnerabilities (OSV), alerts — inline
- T4 S7 S8: HTTPS dashboard — inline
- T5 S5 S7 S8: `monitor` step, `versa monitor`, static release binary — inline
- T6: docs (en/es), schema, CHANGELOG, E2E, independent verification (risk items 2 and 5)
- T7 S9 S10 S12: brand, `manage.go`, `files.go`, dashboard sections — inline (T1-T6: commit 9a88e81)
- T8 S11: `notify.Mail` for alerts and deploys — inline
- T9: docs, E2E, independent verification (risk items 2 and 5)

## Log
- L1 (2026-12-29) "agregalos todos y tambien estaba pensando en crear un demon que se pueda instalar si se quiere, para poder monitorear el server directamente habilitando una url y un puerto, por ejemplo el 9000, con clave claramente, que al entrar muestre un dashboard con graficos, listado de vulnerabilidades que podemos tener con los paquetes instalados y muchas cosas más, ya seria extender versa al server pero sólo a pedido"
- L (2026-12-29) "ya lo instale, está buenisimo, pero hay que darle más identidad al dashboard de versaDeploy, colores, nombre, favicon, etc..., y tambien más herramientas onda webmin donde pueda instalar o reiniciar el servidor, no sé si se puede, el deamon estará corriendo siempre, entonces hay que agregarle la posibilidad de enviar correo en caso de que salte alguna alerta ya sea por seguridad o que se sature algo del servidor (disco-ram-cpu-etc), tambien deberia tener la posibilidad de abrir algun proyecto instalado por versa y mirar los archivos, editar, casi lo mismo que hace versaDeploy en su UI"
- Verification (independent): no critical findings; fixed the save race, reboot vs. starting job, lock held while starting jobs, partial test alert, sign-out revocation, audit of opened files, lockout extension, .env upload mode and STARTTLS downgrade. Accepted: the web process sees the password when it is typed.
- Decision: the web process stays unprivileged; the root collector runs a fixed list of actions through a unix socket after checking the password again. No web terminal and no rollback from the dashboard.
- Evidence T7-T9: unit tests with -race, lint, Windows/macOS builds and `TestMonitor` on Ubuntu 24.04, Debian 12, Rocky 9 and Alma 9 green with the final code. Not tested: a real reboot (stubbed) and a real SMTP provider.
- Fix after the first real use: files are opened as `deploy_user`, not as the owner of the folder (it can be root). `TestMonitor/rocky` green with a root-owned folder.
