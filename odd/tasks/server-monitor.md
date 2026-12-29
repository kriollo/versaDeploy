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
- S8 (assumption) Everything is opt-in; the web process is unprivileged, HTTPS only and read-only; it can be removed.

## Tasks
- T1 S1 S2 S3 S6: provision steps system, updates, ssh_hardening and DB versions — inline
- T2 S4: `internal/monitor` probe + checks, `versa doctor` — inline
- T3 S5 S7: collector, vulnerabilities (OSV), alerts — inline
- T4 S7 S8: HTTPS dashboard — inline
- T5 S5 S7 S8: `monitor` step, `versa monitor`, static release binary — inline
- T6: docs (en/es), schema, CHANGELOG, E2E, independent verification (risk items 2 and 5)

## Log
- L1 (2026-12-29) "agregalos todos y tambien estaba pensando en crear un demon que se pueda instalar si se quiere, para poder monitorear el server directamente habilitando una url y un puerto, por ejemplo el 9000, con clave claramente, que al entrar muestre un dashboard con graficos, listado de vulnerabilidades que podemos tener con los paquetes instalados y muchas cosas más, ya seria extender versa al server pero sólo a pedido"
