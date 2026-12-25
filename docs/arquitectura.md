# Arquitectura

Un solo programa en Go. El servicio (`srvmon serve`) recolecta datos, evalúa alertas, sirve la
web y alimenta el teléfono. La TUI y la CLI leen el equipo local por su cuenta o, con `--url`,
consultan la API de otro srvmon.

```
 gopsutil ──► collector ─┐
 journal / Event Log ────┼─► Engine ─┬─► servidor web (API + SSE) ─► navegador, --url
 archivos de log ────────┘     │     ├─► TUI y CLI
                               │     └─► phone (adb forward) ─► app Android
                               └─► alertas ─► alerts.jsonl, webhook, Telegram
```

## Archivos

| Archivo | Responsabilidad |
|---|---|
| `main.go`, `cli.go`, `tui.go` | Comandos, salida de consola y panel interactivo |
| `types.go` | Tipos compartidos, la interfaz `Source` y la limpieza de textos |
| `engine.go` | Estado en memoria, historial y difusión de eventos |
| `collector.go` | CPU, memoria, discos, red y procesos |
| `access.go` | Interpreta mensajes de sshd, sudo, su, login, xrdp y cuentas |
| `winevent.go` | Interpreta eventos de Windows (probable en cualquier sistema) |
| `logs_file.go` | Sigue archivos de log, incluso si rotan |
| `platform_linux.go`, `platform_windows.go` | Journal o Event Log, sesiones, servicios e instalación |
| `alerts.go` | Reglas, historial y notificaciones |
| `server.go`, `client.go` | API web y su cliente |
| `phone.go`, `android/` | Panel del teléfono: lado servidor y app |
| `remote.go` | Copia en vivo de otros servidores para el teléfono |
| `web/` | Interfaz web, sin dependencias y embebida en el ejecutable |

## Datos

- **Métricas:** cada `interval_seconds` (2 s). Se guardan unas 2 h a resolución completa con el
  valor por defecto y 24 h en medias por minuto, solo en memoria.
- **Logs:** hasta 10 000 accesos y 3 000 entradas del sistema en memoria. Al arrancar se releen
  del registro del sistema; el historial leído no dispara alertas.
- **Alertas:** en `alerts.jsonl`, una línea por cambio. Al reiniciar se conservan las últimas 500.

## Decisiones de seguridad

- **La web escucha en `127.0.0.1` por defecto** y no arranca sin contraseña.
- La contraseña se guarda como PBKDF2-SHA256. Cinco fallos desde una IP la bloquean un minuto.
  La sesión es una cookie `HttpOnly` y `SameSite=Strict` de 12 h.
- **Los logs no son de fiar:** quien ataca elige su nombre de usuario. Se quitan los caracteres de
  control y la web solo inserta texto, nunca HTML.
- En Linux se comprueban los campos `_UID` y `_EXE` del journal, para que un usuario local no
  pueda fingir accesos con `logger -t sshd`.
- En Linux el servicio usa un usuario dinámico sin privilegios. Solo con `--phone` puede acceder
  a dispositivos USB. En Windows se ejecuta como LocalSystem, necesario para leer el registro
  de seguridad, y la configuración solo es accesible para administradores.

## Panel del teléfono

Android 4.4 no admite `adb reverse`, así que la app escucha y el servidor conecta:

1. Cada 3 s se consulta `adb devices`.
2. Si hay un teléfono autorizado, se instala o actualiza la app y se abre.
3. `adb forward` enlaza un puerto local con el socket `srvmon-panel` del teléfono.
4. La app saluda con `srvmon 1`. El servidor envía una línea JSON por intervalo, con un elemento por servidor, y la app
   responde `ok`, o `bye` si se cierra con «Atrás».

La app solo acepta conexiones de adb y no tiene permiso de Internet. Los textos llegan ya
formateados: la app se limita a dibujarlos con Canvas, sin WebView.

`android/build.sh` firma el APK con `android/panel.keystore`, que no se publica. Si no existe
crea otra clave; srvmon detecta la firma distinta y reinstala la app.
