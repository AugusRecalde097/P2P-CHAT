# P2P-chat

Chat P2P en Go con TUI interactiva, cifrado por enlace, handshakes firmados y un modelo de enrutamiento básico para experimentos de red distribuida.

## Estado actual del sistema

El proyecto ya funciona como un prototipo funcional de red P2P con:

- Conexiones TCP directas entre nodos.
- Generación de claves ECDH P-256 y pares de firma ed25519 por nodo.
- Handshakes firmados para validar la identidad del peer antes de aceptar la sesión.
- Derivación de una clave compartida por enlace para cifrar mensajes directos con AES-256-GCM.
- Enrutamiento de mensajes con múltiples siguientes saltos, anuncios de peers con split horizon para evitar rutas circulares obsoletas, propagación limitada de peers conocidos y ACKs para confirmación de entrega.
- TUI interactiva con conversación e información de peers en una sola pantalla.
- CLI opcional con comandos para conectar, listar peers, enviar mensajes directos o globales y cambiar nick.

## Qué está implementado hoy

### Red y conexión

- El nodo escucha en un puerto TCP y acepta conexiones entrantes.
- Se pueden abrir conexiones salientes con `/connect <ip:port>`.
- Cada peer se registra en el nodo y se almacena en un mapa interno de peers activos.
- Se aplica un límite máximo de peers conectados y un esquema simple de rate limiting por conexión.

### Criptografía

- Se usan claves ECDH P-256 para derivar una clave compartida por enlace.
- Se usan firmas ed25519 sobre el payload del handshake para reducir spoofing y poisoning simples.
- Los mensajes directos pueden cifrarse con AES-256-GCM cuando existe una clave compartida con el peer remoto.
- La identidad del nodo (ID y claves privadas) se persiste y se reutiliza entre reinicios.
- En producción, la ruta de identidad puede cambiarse con `P2P_CHAT_IDENTITY_FILE`. En desarrollo, esa variable se ignora y se usa un archivo distinto por puerto (`identity-dev-<puerto>.json`) para permitir varios nodos locales.

### Mensajería

- Los mensajes de tipo `chat` soportan difusión global y mensajes dirigidos a un peer específico.
- El sistema usa TTL para evitar retransmisiones infinitas.
- Los ACKs se envían cuando un mensaje dirigido llega a su destinatario.
- El nodo guarda un historial local de mensajes y expone comandos para consultarlo.

### TUI y comandos

La TUI se inicia por defecto. El panel muestra peers directos (`●`) e indirectos con ruta conocida (`↗`); los mensajes escritos sin prefijo se envían al chat global. En terminales anchas, usa `↑`/`↓` para seleccionar un peer y `Enter` para activar el modo DM; `Esc` vuelve al chat global. Los comandos disponibles son:

- `/connect <ip:port>` — conectar a otro nodo.
- `/peers` — listar peers directos e indirectos conocidos.
- `/msg <shortID> <mensaje>` — enviar un mensaje directo.
- `/broadcast <mensaje>` — enviar un mensaje a todos los peers conectados.
- `/nick <nuevoNick>` — actualizar el nick del nodo.
- `/sound all|dm|off|status` — elegir avisos para todos los mensajes entrantes, solo DM, ninguno o consultar el modo. `all` es el predeterminado; `on` sigue siendo alias de `all`. El cambio dura hasta salir de la TUI.
- `/history` — volver al final del historial.
- `/graph` — mostrar la vista ASCII de la red.
- `/help` — mostrar la ayuda.
- `/exit` — salir del chat.

El modo predeterminado es `prod`: conserva `identity.json` (o `P2P_CHAT_IDENTITY_FILE`). Usa `--mode dev` para obtener una identidad persistente aislada por puerto; cada instancia debe escuchar en un puerto distinto. Los archivos de identidad de desarrollo se ignoran en Git.

Usa `--cli` para iniciar la interfaz de comandos anterior en lugar de la TUI.

## Estructura del proyecto

- `main.go`: inicializa el nodo y arranca la TUI o, con `--cli`, la CLI.
- `node/`: lógica central del P2P, gestión de peers, eventos, enrutamiento, historial y retransmisión.
- `peer/`: representa una conexión TCP y su loop de lectura/escritura.
- `protocol/`: definiciones de mensajes JSON (`handshake`, `chat`, `ack`) y payloads.
- `crypto/`: utilidades para ECDH, AES-GCM y firmas ed25519.
- `cli/`: interfaz de línea de comandos.
- `tui/`: interfaz de terminal interactiva.
- `transport/`: directorio reservado para futuras abstracciones de transporte.

## Flujo de funcionamiento

1. El nodo genera un par ECDH y un par de firma ed25519.
2. Al conectar, se intercambia un `handshake` con `SignPublicKey` y `Signature`.
3. El receptor valida la firma, deriva la clave compartida y prepara el peer para mensajes cifrados por enlace.
4. Los mensajes directos se cifran con AES-256-GCM usando esa clave compartida.
5. Los mensajes globales o reencaminados usan TTL y se propagan de forma controlada.

## Limitaciones actuales

El proyecto sigue siendo un prototipo y tiene varias limitaciones importantes:

- No hay una infraestructura de confianza real (PKI/CA); las firmas de handshake ayudan, pero no resuelven identidad verificable a largo plazo.
- El cifrado actual es hop-by-hop por enlace, no end-to-end para mensajes privados.
- El enrutamiento es básico y depende de la propagación de peers conocidos.
- No hay almacenamiento persistente ni recuperación de estado tras reinicio.
- La cobertura automatizada es parcial; hay pruebas de integración para handshakes, enrutamiento y retiro de rutas entre nodos.
- La carpeta `transport/` está vacía y está preparada para una abstracción más limpia del transporte.

## Dependencias

- `github.com/google/uuid`
- `github.com/fatih/color`
- `charm.land/bubbletea/v2`
- `charm.land/bubbles/v2`
- `charm.land/lipgloss/v2`

Instalación:

```bash
go mod download
```

## Cómo ejecutarlo

Terminal 1 (TUI):

```bash
go run . --mode dev 5000 Alice
```

Terminal 2:

```bash
go run . --mode dev 5001 Bob
```

Dentro de la TUI, escribe `/connect 127.0.0.1:5000` para conectar. Para usar la CLI anterior:

```bash
go run . --mode dev --cli 5001 Bob
```
