# Always-on Kubernetes Event controller

A Go controller that turns Kubernetes Warnings into service-level issues. Built from Denys’s *Always-on Agents* lab prompts, this implementation lives in `alwayson-rebuild/` alongside the reference controller at the repository root.

When a `lab-checkout` Pod fails to schedule, Kubernetes can report the same problem repeatedly. The controller looks up `lab-checkout` in X-Ray, uses the service’s blast radius to set an initial severity, and groups later observations of the same problem on that Pod into one open issue. Each observation retains its Event UID and resource version so you can trace the issue back to Kubernetes.

![Workspace showing the service graph and a chat answer tracing checkout dependencies across two hops](docs/screenshots/workspace-dependencies.png)

For the engineering trade-offs behind the two implementations, read the [comparison with Denys’s reference controller](docs/controller-comparison.md).

## What it does

- Watches `events.k8s.io/v1` Events in one namespace. Logs distinguish Events loaded at startup from later watch notifications.
- Opens issues for Warnings that meet the configured blast-radius threshold. An optional Gemini decision reviews severity. If the call fails, the issue retains its starting severity and records the reason.
- Runs reflection when issues change and on a schedule. The health view compares the stored summary with the current open issues.
- Exposes issues, Events, services, dependencies, health, and model usage through MCP. The browser workspace supports service filtering, text chat, and voice.
- Tracks per-model usage in X-Ray and enforces configured limits.

## Build and test

Run this block from `alwayson-rebuild/`. The project uses Go 1.27.4. The Markdown renderer tests have also been verified with Node.js 22.16.

```sh
(
  set -eu
  go mod download
  go mod verify
  go test -count=1 ./...
  node --test internal/ui/markdown.test.mjs
  mkdir -p bin
  go build -mod=readonly -trimpath -buildvcs=false -ldflags='-s -w' \
    -o bin/alwayson ./cmd/alwayson
  ./bin/alwayson --help
)
```

## Try the Event watcher

This is the smallest live run. It needs a reachable Kubernetes cluster and a reader with `list` and `watch` access to Events in the selected namespace. The command uses the kind lab’s reader and runs independently of X-Ray and Gemini.

```sh
./bin/alwayson \
  --kubeconfig="$HOME/.config/always-on/kind/event-reader.kubeconfig" \
  --context=alwayson-reader \
  --namespace=alwayson-lab \
  --skip-info=false \
  --log-format=console
```

Wait for `Event cache synced`. In a second terminal, list the same Events and match the `UID` column to `event_uid` in the controller log. `initial_list=true` identifies an Event that already existed when the watcher started.

```sh
kubectl \
  --kubeconfig="$HOME/.config/always-on/kind/event-reader.kubeconfig" \
  --context=alwayson-reader \
  --namespace=alwayson-lab \
  get events.events.k8s.io \
  -o 'custom-columns=OBJECT:.regarding.name,REASON:.reason,COUNT:.series.count,UID:.metadata.uid'
```

For the full workspace, follow the [step-by-step build and run guide](skills/build-always-on-agent/SKILL.md). It includes the complete launch commands for X-Ray, Gemini, the browser UI, and the read-only Kubernetes and GitHub MCP integrations. The lab UI listens at `http://127.0.0.1:18114/`. Model selection, limits, and other options are documented in the [CLI flag reference](docs/flags.md).

## What survives a restart

Open issues belong to the controller process. X-Ray stores Event and issue notes, system prompts, health summaries, and daily model usage. On restart, the informer loads the Events already present in Kubernetes. A subsequent Warning add or update can reopen an issue. Until then, the live issue count can be zero even while a Pod is still Pending.

## Screenshots

**Issues.** A scheduler Warning for a synthetic checkout Pod appears as an open issue.

![Issues view showing an open FailedScheduling warning for lab-checkout](docs/screenshots/issues.png)

**Model usage.** Each model has its own request and token counters. The dashboard also shows voice minutes, estimated cost, and calls blocked by a limit.

![Model usage dashboard showing per-model limits, consumption, and blocked requests](docs/screenshots/model-usage.png)
