# Workspace UI

The controller embeds the files in `internal/ui/static/`. Rebuild the Go binary after editing them. The browser loads plain JavaScript ES modules from the same origin as the MCP listener.

The service graph shows catalog ownership. Selecting a service scopes the Events and issues views. Each refresh reads the existing tool handlers. The health panel shows the most recent stored reflection with its timestamp. Issue rows belong to the current process.

Render records and model text with DOM nodes and textContent. Text chat consumes POST /api/chat as a stream of tool, text, error and done events. Voice opens /api/voice on demand. The microphone supplies 16 kHz mono PCM16 and the browser plays the model's 24 kHz PCM16 reply. Stop voice releases the microphone and the session. Model calls and API credentials stay in the controller.
