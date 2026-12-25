# Comandos de srvmon

`srvmon help` muestra un resumen. En Windows usa la ruta completa,
`& "C:\Program Files\srvmon\srvmon.exe"`, en una consola de Administrador y sin `sudo`.

## Consultar

| Comando | Para qué sirve |
|---|---|
| `srvmon tui` | Panel interactivo a pantalla completa |
| `srvmon status` | Resumen: CPU, memoria, discos, red, sesiones |
| `srvmon status --watch` | El mismo resumen, actualizándose; se sale con Ctrl+C |
| `srvmon access` | Últimos accesos: SSH, RDP, consola, `sudo` y cuentas |
| `srvmon logs` | Últimos avisos y errores del sistema |
| `sudo srvmon alerts` | Historial de alertas del servicio |

| Opción | Vale en | Efecto |
|---|---|---|
| `-f` | `access`, `logs`, `alerts` | Sigue en tiempo real |
| `-n 100` | `access`, `logs`, `alerts` | Cuántas entradas mostrar (30 por defecto, `-1` para todas) |
| `--failed` | `access` | Solo intentos fallidos |
| `--user ana` | `access` | Solo ese usuario |
| `--ip 203.0.113.7` | `access` | Solo esa IP |
| `--errors` | `logs` | Solo errores, sin avisos |
| `--json` | todos menos `tui` | Un objeto JSON por línea, para scripts |
| `--url URL` | todos | Consulta otro servidor, o el servicio local |

Se pueden combinar:

```sh
srvmon access -f --failed                    # ataques en vivo
srvmon access -n -1 --user ana               # todo lo registrado de ana
srvmon tui --url http://192.168.1.20:8765    # panel de otro servidor
srvmon access -n -1 --failed --json | jq -r .access.ip | sort | uniq -c | sort -rn
```

Con `--url` se pide la contraseña web de ese servidor, o se toma de `SRVMON_PASSWORD`.

Sin `--url`, estos comandos leen el equipo directamente, funcione o no el servicio. Por eso
`status` no incluye el estado del teléfono, y sin `sudo` tampoco los servicios vigilados. Para ver
lo mismo que el servicio, usa `--url` con su propia dirección.

### Teclas de `srvmon tui`

| Tecla | Acción |
|---|---|
| `1` a `4`, `Tab`, `←` `→` | Cambiar de vista: resumen, accesos, logs, alertas |
| `↑` `↓`, `RePág` `AvPág`, rueda | Desplazarse |
| `g` / `G` | Ir al principio / volver al final |
| `/` | Buscar; `Intro` confirma |
| `f` | Solo fallos, errores o alertas activas, según la vista |
| `Esc` | Quitar búsqueda y filtro |
| `q` | Salir |

## Administrar

| Comando | Para qué sirve |
|---|---|
| `sudo ./srvmon-linux-amd64 install` | Instala o actualiza el servicio, que arranca con el equipo |
| `… install --listen IP:PUERTO` | Además cambia dónde escucha la web |
| `… install --phone` | Además activa el panel del teléfono |
| `sudo srvmon passwd` | Cambia la contraseña web |
| `sudo srvmon phone` | Diagnostica la conexión con el teléfono |
| `sudo srvmon server list` | Muestra los otros servidores vigilados |
| `sudo srvmon server add URL --name NOMBRE` | Añade uno; pide su contraseña web |
| `sudo srvmon server remove NOMBRE` | Lo quita |
| `sudo srvmon uninstall` | Elimina el servicio; conserva configuración e historial |
| `srvmon version` | Versión instalada |

`passwd` y los cambios de `server` se aplican al reiniciar el servicio.

`install` conserva la configuración, así que no hace falta repetir `--listen` ni `--phone`.

Para pruebas, sin instalar nada: `srvmon init --config prueba.json` crea una configuración y
`srvmon serve --config prueba.json` arranca la web en primer plano.

## Servicio

| Acción | Ubuntu | Windows |
|---|---|---|
| Estado | `systemctl status srvmon` | `Get-Service srvmon` |
| Reiniciar | `sudo systemctl restart srvmon` | `Restart-Service srvmon` |
| Parar | `sudo systemctl stop srvmon` | `Stop-Service srvmon` |
| Mensajes en vivo | `journalctl -u srvmon -f` | `Get-Content C:\ProgramData\srvmon\srvmon.log -Wait` |

## Actualizar

```sh
cd server-monitor
git pull
./build.sh
sudo ./dist/srvmon-linux-amd64 install
```

La app del teléfono se actualiza sola.

## Desinstalar del todo

```sh
sudo srvmon uninstall
sudo rm -r /etc/srvmon /var/lib/private/srvmon /var/lib/srvmon   # borra configuración y alertas
```
