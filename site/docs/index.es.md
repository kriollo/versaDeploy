---
hide: [navigation, toc]
---

<div class="hero" markdown>
![versaDeploy](assets/logo.webp)

# versaDeploy

Deploys atómicos a tu VPS Linux, por SSH y sin agentes.<br>
PHP, Node, Python y Go. Gratis y open source (MIT).

[Primeros pasos](start.md){ .md-button .md-button--primary } [Ver los videos](videos.md){ .md-button } [GitHub](https://github.com/kriollo/versaDeploy){ .md-button }
</div>

<video controls preload="metadata" src="https://github.com/kriollo/versaDeploy/releases/download/media/00-intro.mp4">
  <track kind="captions" src="/media/00-intro.vtt" srclang="es" label="Español" default>
</video>

```bash
curl -fsSL https://raw.githubusercontent.com/kriollo/versaDeploy/main/install.sh | sh
versa deploy production
```

<div class="grid cards" markdown>

-   :material-lightning-bolt: **Cero downtime**

    Cada deploy es una carpeta nueva; se activa cambiando un enlace simbólico. Si una migración, un servicio o el health check fallan, vuelve solo a la versión anterior.

-   :material-upload: **Solo sube lo que cambió**

    Compila en tu computador (composer, npm, Go) y compara cada archivo con SHA256. `vendor`, `node_modules` y los virtualenv se reutilizan.

-   :material-server: **Prepara el servidor**

    La vista Services instala nginx o Apache, PHP-FPM o FrankenPHP, PostgreSQL o MariaDB, Redis, Node, Python, SSL, fail2ban, backups y cron. Sin romper lo que ya existe.

-   :material-console: **Todo desde la terminal**

    Una interfaz para ver releases, editar el `.env` del servidor, revisar logs, abrir una terminal remota y hacer rollback.

-   :material-shield-check: **Seguro por defecto**

    No necesita agentes en el servidor (el monitor es opcional), verifica su llave SSH, los secretos nunca salen de él, y las actualizaciones se verifican con sha256.

-   :material-account-group: **Para equipos y CI**

    Historial de cada deploy, producción solo desde tags, avisos por correo, Slack, Discord, Teams o Telegram, y GitHub Actions listo para usar.

-   :material-monitor-dashboard: **Un dashboard, si lo quieres**

    Gráficos, vulnerabilidades y alertas por correo desde el propio servidor. También puede administrarlo. [Ver abajo](#dashboard).

</div>

## El dashboard del servidor { #dashboard }

Se abre en **`https://tu-dominio:9000`**, con usuario `admin` y la clave que elijas. Es opcional: se instala con unas líneas en `deploy.yml` y se quita con un comando. Muestra el uso del servidor, qué necesita atención, las vulnerabilidades conocidas de lo que tienes instalado, los respaldos y los certificados, y avisa por correo o webhook cuando algo se satura o se cae.

```yaml
provision:
  monitor:
    password: ${MONITOR_PASS}
    port: 9000          # opcional: 9000 es el valor por defecto
```

![Resumen del dashboard con gráficos de CPU, memoria, carga, peticiones, red y disco](assets/dashboard-overview-es.webp)

Si activas la administración (`manage: true`), también reinicia servicios, instala actualizaciones y herramientas, y reinicia el servidor. Pide la clave otra vez y registra cada acción.

![Pantalla Administrar con actualizaciones, instalación de herramientas y servicios](assets/dashboard-manage-es.webp)

Y abre los archivos de cada proyecto para verlos, editarlos, subirlos o descargarlos, siempre con el usuario de deploy, nunca como root.

![Editor de archivos con el .env de un proyecto de ejemplo](assets/dashboard-editor-es.webp)

[Cómo instalarlo](reference/SERVICES.md#11-monitor-alerts-and-versa-doctor){ .md-button }

## Funciona con

**Frameworks:** Laravel, versaWYS y cualquier app PHP con Composer · Next.js, Nuxt y Node · FastAPI, Flask y Django · Go (Gin y otros) · SPA con Vite.
**Servidores:** Ubuntu, Debian, Rocky Linux, AlmaLinux y RHEL (instalación del stack); los deploys funcionan incluso en servidores antiguos como CentOS 5.

¿Cómo se compara con Forge, Deployer, Kamal o Coolify? Mira la [comparación](compare.md).
