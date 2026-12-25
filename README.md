# srvmon

Monitor para Ubuntu Server y Windows Server en un único ejecutable, sin dependencias:
métricas, accesos remotos (SSH, RDP), logs importantes y alertas, todo en tiempo real.
Se puede consultar desde la web, desde un panel de consola (TUI) o con comandos (CLI).

Documentación: [comandos](docs/comandos.md) · [arquitectura](docs/arquitectura.md) · [API web](docs/api.md) ·
[solución de problemas](docs/solucion-de-problemas.md)

## Compilar

El repositorio no incluye los ejecutables. Necesitas [Go](https://go.dev/dl) 1.27.5 o posterior; el
de `apt` suele ser más antiguo. Para usar el oficial sin `sudo`, en un equipo Intel o AMD:

```sh
curl -fLO https://go.dev/dl/go1.27.5.linux-amd64.tar.gz
echo "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91  go1.27.5.linux-amd64.tar.gz" | sha256sum -c &&
  mkdir -p ~/go-sdk && tar xzf go1.27.5.linux-amd64.tar.gz -C ~/go-sdk
export PATH=$HOME/go-sdk/go/bin:$PATH
```

Después, en la carpeta del proyecto:

```sh
./build.sh
```

Genera en `dist/` los de Linux (amd64 y arm64) y Windows (amd64), desde cualquier sistema con `sh`.

## Instalar

**Ubuntu**

```sh
sudo ./dist/srvmon-linux-amd64 install
```

**Windows Server** (PowerShell como Administrador)

```powershell
.\srvmon-windows-amd64.exe install
```

Instala el servicio, lo arranca y muestra **una sola vez** la contraseña web. Si la pierdes,
pon otra con `sudo srvmon passwd` y reinicia el servicio.
Para actualizar, ejecuta `install` con el ejecutable nuevo: conserva la configuración.
En Windows el ejecutable queda en `C:\Program Files\srvmon`, que no se añade al PATH.

## Abrir la web

Por defecto solo escucha en `127.0.0.1:8765`. Para entrar desde otro equipo:

- **Túnel SSH (recomendado):** `ssh -L 8765:127.0.0.1:8765 usuario@servidor` y abre <http://localhost:8765>.
- **VPN o red de confianza:** `sudo srvmon install --listen IP_DE_LA_VPN:8765`.
  En Windows abre además el puerto, limitado a tu red:
  `New-NetFirewallRule -DisplayName srvmon -Direction Inbound -Protocol TCP -LocalPort 8765 -RemoteAddress 192.168.1.0/24 -Action Allow`

Si el puerto 8765 ya está ocupado, elige otro: `sudo srvmon install --listen 127.0.0.1:8770`.

Sin TLS la contraseña viaja sin cifrar: no lo expongas a Internet por HTTP. Usa un proxy
inverso con HTTPS, o `tls_cert` y `tls_key` (el servicio debe poder leer ambos archivos).

## Panel en un teléfono Android viejo

Conecta un teléfono con **Android 4.4 o superior** a un USB del servidor y mostrará las
métricas a pantalla completa. srvmon instala la app, la abre y enciende la pantalla. No usa
Wi-Fi: los datos van por el cable y la app no tiene permiso de Internet.

1. En el servidor: `sudo ./dist/srvmon-linux-amd64 install --phone`. Instala `adb` si falta
   y da al servicio acceso a los dispositivos USB.
   En Windows, descomprime antes [platform-tools](https://developer.android.com/tools/releases/platform-tools)
   en `C:\Program Files\srvmon` e instala el controlador USB (ADB) del fabricante del teléfono.
2. En el teléfono, una sola vez: *Ajustes → Información del teléfono*, toca 7 veces *Número de
   compilación*; luego *Opciones de desarrollo → Depuración USB*.
3. Conecta un cable **de datos**, marca *Permitir siempre desde este ordenador* y acepta.

Desde entonces basta con enchufarlo. Se cambia de página tocando, deslizando o con los botones
de volumen: recursos, procesos y servicios, accesos. «Atrás» cierra el panel hasta que
reconectes el cable. Sin servidor, la pantalla se apaga según los ajustes del teléfono.

Si no aparece: `sudo srvmon phone` dice qué falta. El estado también sale en la web.

- El panel se abre en **cualquier** teléfono que autorice la depuración con este servidor. Para
  limitarlo, pon su número de serie en `phone.serials` (`srvmon phone` lo muestra).
- La pantalla muestra usuarios e IP a quien pase por delante, incluso con el teléfono bloqueado.
- Un teléfono siempre enchufado desgasta su batería: retíralo si notas que se hincha.

## Varios servidores en el mismo teléfono

El servidor con el teléfono puede mostrar también otros, Ubuntu o Windows. En cada uno de los otros:

```sh
sudo ./srvmon-linux-amd64 install --listen IP_ACCESIBLE:8765
```

En el servidor del teléfono, con la contraseña web del otro:

```sh
sudo srvmon server add http://IP_DEL_OTRO:8765 --name nas
sudo systemctl restart srvmon
```

La primera página pasa a resumir todos los servidores; toca uno para ver su detalle. Deslizar a
los lados cambia de página y en vertical, de servidor. Si uno no responde durante un minuto,
se genera una alerta crítica. Con `server list` y `server remove NOMBRE` se gestionan.

La contraseña del otro servidor se guarda sin cifrar en `config.json`, legible solo para el
administrador. Usa Tailscale u otra VPN, o HTTPS, si la red entre ellos no es de confianza.

## Consola

```sh
srvmon tui                      # panel interactivo
srvmon status [--watch|--json]  # resumen
srvmon access -f                # accesos en tiempo real
srvmon access --failed --ip 203.0.113.7
srvmon logs -f --errors
sudo srvmon alerts
```

Todas las opciones, las teclas del panel y cómo actualizar están en [comandos](docs/comandos.md).

Todos aceptan `--url http://servidor:8765` para consultar otro equipo (por ejemplo, tu
Windows desde Ubuntu). La contraseña se pide por teclado o se toma de `SRVMON_PASSWORD`.

Sin `--url`, en Ubuntu tu usuario debe estar en el grupo `adm` o `systemd-journal`; en
Windows hace falta una consola de Administrador para leer el registro de seguridad.

## Qué accesos registra

| | Ubuntu | Windows |
|---|---|---|
| SSH: accesos, fallos y salidas | ✓ | ✓ (OpenSSH Server) |
| RDP: accesos, fallos, reconexiones | ✓ (xrdp) | ✓ |
| Consola local | ✓ | ✓ |
| `sudo` / `su` | ✓ | – |
| Cambios de cuentas | ✓ | ✓ (incluye bloqueos y borrado del registro) |

En Windows no se listan los inicios *correctos* de tipo red (SMB, WinRM), porque son
constantes; los fallidos sí. Los eventos dependen de la directiva de auditoría «Inicio de sesión».

## Configuración

`/etc/srvmon/config.json` o `C:\ProgramData\srvmon\config.json`. Reinicia el servicio tras
editar: `sudo systemctl restart srvmon` o `Restart-Service srvmon`.

| Clave | Significado |
|---|---|
| `watch_services` | Servicios que deben estar activos, p. ej. `["ssh", "nginx"]` o `["W3SVC"]` |
| `log_files` | Archivos de log adicionales que seguir |
| `log_exclude` | Textos que descartar de los logs |
| `alerts.cpu_percent`, `mem_percent`, `disk_percent` | Umbrales; `0` desactiva |
| `alerts.sustained_seconds` | Tiempo que CPU o memoria deben superar el umbral |
| `alerts.bruteforce_attempts`, `bruteforce_window_minutes` | Fallos por IP que cuentan como ataque |
| `alerts.on_login` | Alerta informativa con cada acceso |
| `notify.webhook_url` | Webhook de Slack, Discord o propio |
| `notify.telegram_token`, `telegram_chat_id` | Bot de Telegram |
| `notify.min_level` | `info`, `warning` o `critical` |
| `phone.enabled`, `serials`, `adb_path` | Panel en un teléfono por USB |
| `servers` | Otros servidores (`name`, `url`, `password`); mejor con `srvmon server` |

Cambiar la contraseña: `sudo srvmon passwd` y reinicia el servicio.

Las gráficas (24 h) se guardan en memoria y empiezan de cero al reiniciar; las alertas se
conservan y los accesos se releen del registro del sistema.

## Desarrollo

`go test ./...` y `./build.sh` (requiere Go).

La app del teléfono está en `android/` y su APK (`panel.apk`) va dentro del ejecutable. Si la
cambias, sube `android/VERSION` y ejecuta `android/build.sh` antes de `build.sh`.
