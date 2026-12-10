---
name: build-always-on-agent
description: Build and verify the alwayson-rebuild controller one lab feature at a time, from the Event informer through issue-triggered health summaries and source packaging.
---

# Build the Always-on Agents controller

Run the following blocks in a shell at the root of the extracted module or the lab’s `alwayson-rebuild/` directory. Go 1.27.4 builds the controller. Node 22.16 runs the browser renderer tests. The live checks also use the existing kind cluster, its namespace-scoped reader and the X-Ray port-forward. The full model-enabled launch uses the lab’s Gemini API key.

## 1. Establish the Event path (pages 3–4)

Start at [the entry point](../../cmd/alwayson/main.go). Build a namespaced `events.k8s.io/v1` informer, register its handlers, then start and sync the cache. Use the Event UID for correlation and the `regarding` reference for the affected Pod. Label initial-list deliveries. Read aggregate counts from the Event series. Apply Normal filtering and repeat grouping in the logger so they do not suppress analyzer input. Test cancellation while waiting for sync and repeated updates with a controlled clock.

```sh
go test -count=1 -v ./internal/controller
```

## 2. Connect model and tool clients (pages 5–7)

Put authentication, deadlines and model selection in [the Gemini client](../../internal/gemini/client.go). Route summaries to the fast model, severity choices to Decisions and voice to Live. Add named MCP upstreams and a local MCP server. For X-Ray, search the named catalog and fetch the exact matching service node. These tests exercise model routing, stdio tool discovery, and missing or ambiguous catalog results.

```sh
go test -count=1 -v ./internal/gemini ./internal/mcp ./internal/xray
```

## 3. Turn a Warning into a queryable issue (pages 8–9)

Queue new Warning deliveries from the informer. In [the analyzer](../../internal/analyzer/analyzer.go), resolve the service and calculate starting severity from its catalog blast radius. Append repeat observations to the existing issue. Ask for a model decision on first open when enabled, and keep starting severity on failure. Expose read-only tools for queries on the current issue store, Event cache and service catalog.

```sh
go test -count=1 -v -run 'TestIngestAndDecideOnce|TestNoCatalogMatchHasNoSideEffects|TestIssueQueryReadsStoredStatusAndComposesFilters' ./internal/analyzer ./internal/mcp
```

## 4. Review the workspace and expose it in the browser (pages 10–13)

Load the reflection system prompt from X-Ray, gather live evidence through the query handlers, then store a timestamped health note after a completed pass. Serve browser assets from the Go binary. Stream text chat via the controller, proxy Live audio over WebSocket and filter catalog services in the browser. For graph questions, walk recorded upstream and downstream edges with a separate visited set for each direction. The checks below cover a prompt and health round trip, streamed tool calls and dependency traversal.

```sh
go test -count=1 -v ./internal/reflection ./internal/ui ./internal/mcp
```

## 5. Add usage limits and check the health banner (pages 14–16)

Reserve a request against its model budget before dispatch. Store daily counters per workspace and model in X-Ray. Render completed assistant replies as Markdown, and drive the voice button from session readiness. Connect issue opens, status changes and severity changes to the reflection worker. Give it a snapshot of the open issues, correct conflicting summaries, and compare the stored snapshot version with current state before displaying the result.

```sh
(
  set -e
  go test -count=1 -v ./internal/usage ./internal/ui ./internal/reflection ./internal/mcp
  node --test internal/ui/markdown.test.mjs
)
```

## 6. Build the distributable binary (page 17)

Use the module’s checked-in dependency versions. The release build trims build paths, omits VCS stamping from a surrounding checkout, and strips debugging symbols. For source-level debugging, omit the linker flags. Capture the target platform with the module metadata.

```sh
(
  set -e
  go version
  go mod download
  go mod verify
  go test -count=1 ./...
  node --test internal/ui/markdown.test.mjs
  mkdir -p bin
  go build -mod=readonly -trimpath -buildvcs=false -ldflags='-s -w' -o bin/alwayson ./cmd/alwayson
  go version -m ./bin/alwayson
  ./bin/alwayson --help
)
```

## 7. Check the source package independently

This creates a source archive in `bin/` and extracts it into a new temporary directory. Rebuild there to exercise the packaged Go files, static UI, module pins and tests. Both builds use the same local platform and Go toolchain.

```sh
(
  set -e
  mkdir -p bin
  COPYFILE_DISABLE=1 tar --exclude='.DS_Store' --exclude='__pycache__' -czf bin/alwayson-rebuild-src.tar.gz \
    README.md .gitignore go.mod go.sum cmd internal docs examples skills
  verify_dir="$(mktemp -d)"
  tar -xzf bin/alwayson-rebuild-src.tar.gz -C "$verify_dir"
  cd "$verify_dir"
  go mod download
  go mod verify
  go test -count=1 ./...
  node --test internal/ui/markdown.test.mjs
  mkdir -p bin
  go build -mod=readonly -trimpath -buildvcs=false -ldflags='-s -w' -o bin/alwayson ./cmd/alwayson
  ./bin/alwayson --help
  printf 'Verified extracted source in %s\n' "$verify_dir"
)
```

## 8. Check the running lab

The reader-only command in the [README](../../README.md) verifies cache sync without starting another analyzer. To query the existing X-Ray port-forward and the running page 16 controller, run this block from the module root. The first command should return the exact `lab-checkout` catalog node. The second reports the latest reflection and the controller’s live issue counts when analysis is enabled.

```sh
(
  set -e
  ./bin/alwayson --mcp-server=xray=http://127.0.0.1:18085/mcp \
    --xray-map=lab-services --xray-lookup=lab-checkout --log-level=warn
  ./bin/alwayson --mcp-server=reader=http://127.0.0.1:18114/mcp \
    --mcp-check=reader --mcp-call=get_health --mcp-args='{"workspace":"alwayson-lab"}' --log-level=warn
)
```

When starting a fresh controller on a free port 18114, use the following full launch from the module root. This is the page 16 lab configuration. It uses Flash Lite for chat and reflection, keeps catalog starting severity, and sets a five-second issue debounce for the exercise. Wait for `Event cache synced` and open [Workspace](http://127.0.0.1:18114/).

```sh
GEMINI_API_KEY="$(cat "$HOME/.config/always-on/gemini.key")" \
  ./bin/alwayson \
  --kubeconfig="$HOME/.config/always-on/kind/event-reader.kubeconfig" \
  --context=alwayson-reader --namespace=alwayson-lab \
  --mcp-server=xray=http://127.0.0.1:18085/mcp --xray-map=lab-services \
  --mcp-listen=127.0.0.1:18114 --ui --analyze --gemini --gemini-auth=apikey \
  --decisions-severity=false --reflection --reflection-issue-debounce=5s \
  --reflection-model=gemini-3.5-flash-lite --reflection-prompt-seed=docs/reflection-system-prompt.md \
  --chat-model=gemini-3.5-flash-lite --chat-prompt-seed=docs/chat-system-prompt.md \
  --voice-model=gemini-3.8-live
```

## 9. Attach the read-only lab tools (page 18)

The installed stdio launchers live in `$HOME/.config/always-on/bin`. Kubernetes MCP
uses its own single-context kubeconfig for the `alwayson-lab:mcp-reader` service
account. The controller's informer uses the separate Event reader. The GitHub
launcher obtains its credential from the lab GitHub CLI profile and starts the server
in read-only mode. The controller supplies `triageagent-dev` as the owner on each
forwarded GitHub request. The scope applies to the controller tools; the CLI login
has its own permissions.

To launch the **full** workspace with these tools on a free port 18114, run from
the module root. Restarting a previous workspace starts a new in-memory issue store.

```sh
profile="$HOME/.config/always-on"
GEMINI_API_KEY="$(cat "$profile/gemini.key")" ./bin/alwayson \
  --kubeconfig="$profile/kind/event-reader.kubeconfig" \
  --context=alwayson-reader --namespace=alwayson-lab \
  --mcp-server=xray=http://127.0.0.1:18085/mcp --xray-map=lab-services \
  --mcp-server="k8s=cmd:$profile/bin/lab-k8s-mcp" \
  --mcp-server="github=cmd:$profile/bin/lab-github-mcp" \
  --mcp-listen=127.0.0.1:18114 --ui --analyze --gemini --gemini-auth=apikey \
  --decisions-severity=false --reflection --reflection-issue-debounce=5s \
  --reflection-model=gemini-3.5-flash-lite --reflection-prompt-seed=docs/reflection-system-prompt.md \
  --chat-model=gemini-3.5-flash-lite --chat-prompt-seed=docs/chat-system-prompt.md \
  --voice-model=gemini-3.8-live
```

Look for two `read-only controller tools` log lines. The registered names are also
available to chat and voice. Use another terminal at the module root to verify a
real read through each gateway. Kubernetes returns the namespace Pod list; GitHub
returns the README's blob SHA and text.

```sh
(
  set -e
  ./bin/alwayson --mcp-server=reader=http://127.0.0.1:18114/mcp \
    --mcp-check=reader --mcp-call=k8s_pods_list_in_namespace --mcp-args='{}' --log-level=warn
  ./bin/alwayson --mcp-server=reader=http://127.0.0.1:18114/mcp \
    --mcp-check=reader --mcp-call=github_get_file_contents \
    --mcp-args='{"repo":"alwayson","path":"README.md"}' --log-level=warn
)
```
