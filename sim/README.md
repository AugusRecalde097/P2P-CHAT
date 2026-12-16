# Simulador de red P2P

Levanta nodos reales (paquete `node`) conectados por TCP local y mide el protocolo
tal cual está: tráfico de control, convergencia de rutas, enlaces caídos, entrega
de mensajes directos y saltos reales contra el camino mínimo (BFS).

```
go run ./cmd/p2p-sim                                  # 100 nodos, random grado 4, envío n003 → n050
go run ./cmd/p2p-sim -topology ring -rate 1000        # anillo: peor caso para el TTL
go run ./cmd/p2p-sim -topology star                   # estrella: peor caso de carga en un nodo
go run ./cmd/p2p-sim -pairs 3:50,10:80 -json out.json # pares propios y salida JSON
go run ./cmd/p2p-sim -h                               # todas las opciones
```

Para comparar configuraciones del nodo sin tocar el código:

```
-update-interval 250ms  # mínimo entre rondas de anuncios (negativo = una ronda por cambio)
-control-rate 50        # límite de mensajes de control (handshake + routes) por peer y por segundo
```

## Escenarios de referencia

Todos con 100 nodos, `-seed 1` y `-timeout 30s`:

| Archivo | Comando |
|---|---|
| `A-random-rate20` | `-topology random` (rate limit real del nodo: 20 msg/s) |
| `B-random-rate1000` | `-topology random -rate 1000` (aísla el efecto del rate limit) |
| `C-ring` | `-topology ring -rate 1000` |
| `D-star` | `-topology star` |

## Resultados guardados

- `baseline/`: protocolo original, antes de cualquier mejora.
- `results/paso1-ttl/`: después de arreglar el TTL (no se reinicia al reenviar y
  se decrementa una vez por salto en la inundación).
- `results/paso2-handshakes/`: handshakes agrupados (como mucho una ronda cada
  100 ms, sin repetir el mismo contenido al mismo vecino), límite de control
  aparte (50 handshakes/s por peer) y hold-down de 1 s para rutas retiradas.
  Se generó con `-hs-interval` y `-holddown`, flags que ya no existen.
- `results/paso3-distancias/`: vector de distancias. Mensaje `routes` con los
  saltos a cada destino, se elige la ruta más corta, 8 saltos = infinito, split
  horizon; sin hold-down.
- `results/paso4-deltas/`: el primer `routes` a cada vecino lleva la tabla
  completa y los siguientes solo los cambios (`"delta": true`; un destino
  retirado viaja con 8 saltos).
- `results/paso5-eventos-ui/`: los eventos `peers` a la interfaz se agrupan:
  como mucho uno cada 100 ms por nodo (el primero sale enseguida).
- `results/paso6-handshake-liviano/`: el handshake inicial va sin la lista de
  peers y anuncia `"caps": ["routes"]` en el sobre del mensaje; entre nodos
  nuevos no hay segundo handshake (2 por enlace en lugar de 4).

Para medir una mejora nueva, correr los cuatro escenarios con
`-json results/<paso>/<escenario>.json > results/<paso>/<escenario>.txt` y comparar
contra `baseline/`.

## Cómo leer los números

- **Transmisiones**: cuántas veces cruzó un enlace el mensaje. Si es igual al
  óptimo, viajó por un camino mínimo.
- **Rutas faltan/fantasma**: destinos alcanzables que el nodo no conoce, y
  destinos que cree alcanzables pero ya no lo son. Desde el paso 3 solo cuentan
  como faltantes los destinos a 8 saltos o menos (más lejos el TTL no deja
  llegar); en el anillo, eso cambia la comparación con los pasos anteriores.
- **Saltos ≠ óptimo** (desde el paso 3): rutas cuya distancia informada no
  coincide con el camino mínimo real.
- **Msgs/bytes de control**: handshakes más mensajes `routes`.
- **Eventos UI**: eventos `peers` que el nodo envía a la interfaz; cada uno hace
  que la TUI recalcule la lista de peers.
- Cada corrida es una sola muestra con una semilla: las diferencias chicas entre
  corridas son ruido (el orden de los mapas en Go y los tiempos de red varían).
- Las latencias en localhost no son representativas, y en Windows la resolución
  del reloj puede mostrar `0s`.
