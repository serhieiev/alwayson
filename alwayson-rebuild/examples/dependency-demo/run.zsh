#!/bin/zsh
set -eu
demo_dir=${0:A:h}
rebuild_dir=${demo_dir:h:h}
admin=(kubectl --kubeconfig="$HOME/.config/always-on/kind/admin.kubeconfig" --context=kind-alwayson-lab --namespace=alwayson-lab)
key_file="$HOME/.config/always-on/gemini.key"
reader="$HOME/.config/always-on/kind/event-reader.kubeconfig"

[[ -x "$rebuild_dir/bin/alwayson" && -r "$key_file" && -r "$reader" ]] || {
  echo "The demo requires the rebuilt binary, lab Gemini key and reader kubeconfig." >&2
  exit 1
}
for port in 18185 18113; do
  if lsof -nP -iTCP:"$port" -sTCP:LISTEN; then
    echo "Demo port $port is already in use." >&2
    exit 1
  fi
done

"${admin[@]}" apply -f "$demo_dir/kind.yaml"
"${admin[@]}" wait --for=condition=Ready pod/xray-dependency-demo --timeout=5m

forward_log=$(mktemp)
"${admin[@]}" port-forward --address 127.0.0.1 pod/xray-dependency-demo 18185:8085 >"$forward_log" 2>&1 &
forward_pid=$!
trap 'kill "$forward_pid" 2>/dev/null || true; wait "$forward_pid" 2>/dev/null || true; rm -f "$forward_log"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
for attempt in {1..100}; do
  grep -q '^Forwarding from' "$forward_log" && break
  kill -0 "$forward_pid" 2>/dev/null || break
  sleep 0.1
done
if ! grep -q '^Forwarding from' "$forward_log"; then
  cat "$forward_log" >&2
  echo "The demo port-forward did not start." >&2
  exit 1
fi

catalog_ready=0
for attempt in {1..15}; do
  if "$rebuild_dir/bin/alwayson" --mcp-server=xray=http://127.0.0.1:18185/mcp \
      --xray-map=lab-dependency-demo --xray-lookup=lab-checkout --log-level=warn >/dev/null 2>&1; then
    catalog_ready=1
    break
  fi
  sleep 1
done
if (( ! catalog_ready )); then
  echo "X-Ray could not read lab-checkout from the demo map." >&2
  "${admin[@]}" logs pod/xray-dependency-demo -c xray --tail=20
  exit 1
fi

GEMINI_API_KEY="$(<"$key_file")" "$rebuild_dir/bin/alwayson" \
  --kubeconfig="$reader" --context=alwayson-reader --namespace=alwayson-lab \
  --mcp-server=xray=http://127.0.0.1:18185/mcp --xray-map=lab-dependency-demo \
  --mcp-listen=127.0.0.1:18113 --ui --gemini --gemini-auth=apikey \
  --chat-model=gemini-3.5-flash-lite --voice-model=gemini-3.8-live \
  --chat-prompt-seed="$rebuild_dir/docs/chat-system-prompt.md"
