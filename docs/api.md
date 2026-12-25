# API web

Todas las rutas salvo `login` requieren la cookie de sesión; sin ella responden `401`.
Las fechas son milisegundos desde 1970 y las tasas, bytes por segundo.

| Ruta | Devuelve |
|---|---|
| `POST /api/login` | Recibe `{"password": "..."}`; responde `204` y la cookie, `401` o `429` |
| `POST /api/logout` | Cierra la sesión |
| `GET /api/snapshot` | Estado actual: equipo, métricas, sesiones, accesos de 24 h, servicios y teléfonos |
| `GET /api/history?range=15m\|1h\|24h` | Puntos de las gráficas |
| `GET /api/logs?kind=access\|system&limit=500` | Entradas, de la más antigua a la más reciente |
| `GET /api/alerts` | Historial de alertas |
| `GET /api/stream` | Tiempo real (Server-Sent Events): `snapshot`, `log` y `alert` |

Una alerta que cambia de estado se reenvía con el mismo `id`.

```sh
read -rs PASS   # sin comillas dobles ni barras invertidas
printf '{"password":"%s"}' "$PASS" |
  curl -s -c cookies.txt -H 'Content-Type: application/json' -d @- http://127.0.0.1:8765/api/login
curl -s -b cookies.txt http://127.0.0.1:8765/api/snapshot
rm cookies.txt
```

Para usarlo en scripts suele ser más cómodo `srvmon status --json --url ...`.

## Webhook

Cada alerta se envía por `POST` con `text` (Slack), `content` (Discord), `host` y `alert`, que
contiene `id`, `key`, `level`, `title`, `message`, `start`, `end` y `state`. El máximo es de
20 avisos por minuto.
