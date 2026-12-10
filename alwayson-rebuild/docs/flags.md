# CLI flag reference

These are the registered options from the rebuild’s `--help`. Defaults apply before lab overrides. An empty string leaves a path, override or listener unset. Go accepts one or two leading hyphens. Use `--flag=false` to turn a default-on boolean off. Durations accept units such as `5s`, `2m` and `3h`. From the module root, print the help for your binary with the following command.

```sh
./bin/alwayson --help
```

## Event reader and logs

The informer requires a kubeconfig, context and namespace. Use the lab reader. Filtering and deduplication affect log output. The analyzer receives new Warning deliveries independently.

| Flag | Type | Default | Effect |
| --- | --- | --- | --- |
| `--kubeconfig` | string | `empty` | Path to the reader kubeconfig (required for the informer) |
| `--context` | string | `alwayson-reader` | Named kubeconfig context |
| `--namespace` | string | `alwayson-lab` | Namespace to watch |
| `--resync` | duration | `0s` | Local cache resync interval (0 disables periodic resync) |
| `--log-format` | string | `json` | Log format (json or console) |
| `--log-level` | string | `info` | Minimum zerolog level |
| `--skip-info` | bool | `true` | Skip info-level Normal Event adds |
| `--dedup` | bool | `true` | Summarize repeated Event notifications |
| `--dedup-window` | duration | `5m0s` | Window starting at the first observation |
| `--dedup-max-keys` | int | `10000` | Maximum number of active Event groups |

## MCP and the X-Ray catalog

Both lookup modes exit before informer startup. Use either an exact catalog lookup or an MCP check per invocation. A check with a query tool prints its structured JSON to stdout. Logs go to stderr. Give each upstream a unique name. Stdio targets split the program and arguments on whitespace.

| Flag | Type | Default | Effect |
| --- | --- | --- | --- |
| `--mcp-server` | repeatable | `none` | Named upstream (repeatable): name=url or name=cmd:program args |
| `--mcp-header` | repeatable | `none` | HTTP upstream header (repeatable): name:Key=Value |
| `--mcp-listen` | string | `empty` | Serve MCP at /mcp on this address (e.g. 127.0.0.1:8090) |
| `--mcp-check` | string | `empty` | Discover tools, call get_version on this named upstream, and exit |
| `--mcp-call` | string | `empty` | With --mcp-check, call get_issues, get_events, get_services, get_dependencies, get_usage, get_health or a registered k8s_/github_ lab read and print structured JSON |
| `--mcp-args` | string | `{}` | JSON arguments for --mcp-call |
| `--xray-server` | string | `xray` | MCP upstream name for the X-Ray catalog |
| `--xray-map` | string | `lab-services` | X-Ray map to search for services |
| `--xray-lookup` | string | `empty` | Look up this exact catalog service via MCP, print its node and exit |

## Issue analysis

Enable analysis with a connected X-Ray upstream. Thresholds must satisfy `0 ≤ warning < critical ≤ 1`. A failed or disabled severity decision keeps the starting severity.

| Flag | Type | Default | Effect |
| --- | --- | --- | --- |
| `--analyze` | bool | `false` | Analyze new Warning deliveries using the named X-Ray upstream |
| `--threshold-warning` | float | `0.2` | Minimum catalog blast radius to open a warning issue |
| `--threshold-critical` | float | `0.5` | Minimum catalog blast radius to open a critical issue |
| `--decisions-severity` | bool | `true` | Ask Gemini about new issues when --gemini is enabled |
| `--decision-timeout` | duration | `20s` | Maximum time to wait for an issue decision |

## Gemini and usage

The lab launch uses `GEMINI_API_KEY` with `apikey`. In `auto` mode a configured key takes precedence. The alternative ADC path uses the configured Google Cloud project. The Decisions request uses the Developer API key. Model IDs here are configured defaults; the lab launch explicitly selects Flash Lite for chat and reflection.

Repeat `--model-limit` for multiple models. Within one value, supply only the fields to override, for example `gemini-3.5-flash-lite=rpm:10,rpd:100`. The built-in per-model budgets are 20 requests/minute, 200000 tokens/minute, 500 requests/day and 30 voice minutes/day. Daily estimated cost has no cap by default. `cpd` measures estimated USD per day. Each zero limit is unlimited.

| Flag | Type | Default | Effect |
| --- | --- | --- | --- |
| `--gemini` | bool | `false` | Initialize the Gemini client alongside the informer |
| `--gemini-check` | bool | `false` | Summarize a fixed sample with the fast model and exit |
| `--gemini-auth` | string | `auto` | auto (key first), apikey or adc |
| `--gemini-project` | string | `empty` | Vertex AI project (defaults to GOOGLE_CLOUD_PROJECT) |
| `--gemini-location` | string | `global` | Vertex AI location |
| `--gemini-decision-model` | string | `gemini-decision-1` | Decisions API model |
| `--gemini-fast-model` | string | `gemini-3.5-flash-lite` | Summary and classification model |
| `--gemini-live-model` | string | `gemini-3.8-live` | Live session model |
| `--model-limit` | repeatable | `none` | Repeatable model=rpm:N,tpm:N,rpd:N,vpd:N,cpd:N (0 is unlimited) |

## Reflection

A running loop requires analysis, Gemini and X-Ray. Seed-only mode verifies the prompt in X-Ray and exits before starting the informer. A seed file supplies the initial content when the prompt note is missing.

| Flag | Type | Default | Effect |
| --- | --- | --- | --- |
| `--reflection` | bool | `false` | Run scheduled and change-aware workspace reflection with --gemini --analyze |
| `--reflection-model` | string | `gemini-3.8-flash` | Gemini model used for reflection |
| `--reflection-seed-only` | bool | `false` | Verify or seed the X-Ray prompt and exit |
| `--reflection-prompt-key` | string | `reflection-system-prompt` | Name of the prompt note in X-Ray session memory |
| `--reflection-prompt-seed` | string | `empty` | Read this prompt file only if the X-Ray note is missing |
| `--reflection-prompt-ttl` | duration | `5m0s` | Reuse the verified X-Ray prompt for this duration |
| `--reflection-check-interval` | duration | `10m0s` | Interval between reflection checks |
| `--reflection-interval` | duration | `3h0m0s` | Scheduled review interval |
| `--reflection-min-early-gap` | duration | `30m0s` | Minimum interval before a change triggers another pass |
| `--reflection-issue-debounce` | duration | `45s` | Coalesce changes to issue status or severity |
| `--reflection-critical-bypass` | bool | `true` | Let new or escalated warning and critical issues bypass the early-pass gap |
| `--reflection-stale-after` | duration | `6h0m0s` | Review idle workspace summaries after this age |
| `--reflection-timeout` | duration | `5m0s` | Whole reflection pass timeout |
| `--reflection-call-timeout` | duration | `2m0s` | One reflection model request timeout |

## UI, chat and voice

Supply a listener to serve the UI. Text and voice require Gemini. Voice inherits the Live model until overridden. The browser requests microphone access when starting a session.

| Flag | Type | Default | Effect |
| --- | --- | --- | --- |
| `--ui` | bool | `true` | Serve the embedded workspace UI on --mcp-listen |
| `--chat-model` | string | `gemini-3-flash-preview` | Text chat model |
| `--chat-timeout` | duration | `2m0s` | Whole chat request timeout |
| `--chat-prompt-seed` | string | `empty` | Seed the global chat prompt if missing |
| `--voice-model` | string | `empty` | Override --gemini-live-model for UI voice |
