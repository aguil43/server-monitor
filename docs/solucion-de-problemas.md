# Solución de problemas

Empieza por el registro del servicio:

- Ubuntu: `journalctl -u srvmon -n 20 --no-pager`
- Windows: `C:\ProgramData\srvmon\srvmon.log`

## El servicio no arranca

- **`address already in use`:** otro programa usa el puerto. Míralo con `sudo ss -ltnp` y elige
  otro: `sudo srvmon install --listen 127.0.0.1:8770`.
- **Error en `config.json`:** el mensaje indica la clave. Corrígela y reinicia el servicio.

## La web

- **No abre desde otro equipo:** por defecto solo escucha en `127.0.0.1`. Consulta «Abrir la web»
  en el [README](../README.md#abrir-la-web) y revisa el firewall.
- **Olvidé la contraseña:** no se puede recuperar. Pon otra con `sudo srvmon passwd` y reinicia.
- **«Demasiados intentos»:** espera un minuto.

## Otro servidor sale «sin conexión»

Desde el servidor del teléfono, prueba `curl -I http://IP_DEL_OTRO:PUERTO`. Si falla, revisa que el
otro escuche en esa IP (no en `127.0.0.1`) y su firewall. Si cambiaste su contraseña, quítalo y
añádelo otra vez con `srvmon server`. El motivo aparece en el registro del servicio.

## No aparecen accesos

- **Ubuntu, sin sudo:** añade tu usuario a `systemd-journal` (`sudo usermod -aG systemd-journal USUARIO`)
  y vuelve a iniciar sesión.
- **Windows:** usa una consola de Administrador y comprueba que la directiva de auditoría
  registre los inicios de sesión: `auditpol /get /category:*`.

## El teléfono no muestra nada

`sudo srvmon phone` comprueba el servicio y el teléfono.

| Resultado | Qué hacer |
|---|---|
| El servicio no está funcionando | Consulta «El servicio no arranca» |
| No se detecta ningún teléfono | Usa un cable de datos y activa la depuración USB |
| Pide aceptar la depuración | Desbloquea el teléfono, marca «Permitir siempre» y acepta |
| Sin permiso para usar el USB | Repite `sudo srvmon install --phone` y reconecta el cable |
| Ignorado | Añade su número de serie a `phone.serials` |
| Autorizado, pero sin panel | Reconecta el cable y mira el registro del servicio |

- **Honor y Huawei** desactivan la depuración en «solo carga». Activa «Permitir depuración ADB en
  modo solo carga» o elige «Transferir archivos».
- **Lo cerraste con «Atrás»:** no se reabre hasta que reconectes el cable.
- **Usas `adb` para desarrollar en el mismo equipo:** ambos comparten el servidor adb del puerto
  5037, y la clave autorizada es la de quien lo abrió primero.
