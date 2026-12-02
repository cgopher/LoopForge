#!/usr/bin/env bash
# End-to-end check for a bundled browser image: starts a throwaway workspace
# container and its browser sidecar, then drives Chromium through the CDP relay
# and the Playwright MCP. Both containers are removed on exit.
#
#   bash scripts/smoke-browser-image.sh loopforge-platform:browser-bundled
set -euo pipefail
image="${1:?Usage: bash scripts/smoke-browser-image.sh IMAGE}"
owner=lf-smoke-owner
sidecar=lf-smoke-browser
workspace="$(mktemp -d "${TMPDIR:-/tmp}/lf-smoke.XXXXXX")"

cleanup() {
  docker rm -f "$sidecar" "$owner" >/dev/null 2>&1 || true
  rm -rf "$workspace"
}
trap cleanup EXIT

printf '<!doctype html><title>loopforge smoke</title><h1 id="t">browser ok</h1>\n' > "$workspace/index.html"

echo "== workspace container and browser sidecar =="
docker run -d --name "$owner" --network none --entrypoint sh "$image" -c 'sleep 900' >/dev/null
docker run -d --name "$sidecar" --init \
  --label agentflow.browser.run=smoke-run \
  --label agentflow.browser.owner="$owner" \
  --network "container:$owner" \
  --cap-drop=ALL --security-opt no-new-privileges --shm-size 512m \
  -v "$workspace:/workspace" -w /workspace \
  -e AGENTFLOW_BROWSER_OUTPUT=/workspace/.agentflow/browser \
  -e AGENTFLOW_BROWSER_SCALE=2 \
  --entrypoint /opt/agentflow/entrypoint.sh "$image" >/dev/null

ready=false
for _ in $(seq 1 60); do
  if docker exec "$sidecar" node -e 'fetch("http://127.0.0.1:9222/json/version").then(()=>process.exit(0),()=>process.exit(1))' 2>/dev/null; then
    ready=true
    break
  fi
  sleep 1
done
if [[ "$ready" != true ]]; then
  docker logs "$sidecar" >&2 || true
  echo "Chromium did not open CDP within 60s." >&2
  exit 1
fi
echo "chromium: $(docker exec "$sidecar" node -e 'fetch("http://127.0.0.1:9222/json/version").then(r=>r.json()).then(j=>console.log(j.Browser))')"

echo "== sidecar process =="
docker exec "$sidecar" sh -c 'ps -o args= -p 1 | head -1'
if [[ "$(docker inspect --format '{{json .HostConfig.PortBindings}}' "$sidecar")" != "{}" ]]; then
  echo "Sidecar must not publish ports." >&2
  exit 1
fi
echo "network: $(docker inspect --format '{{.HostConfig.NetworkMode}}' "$sidecar")"

echo "== CDP relay =="
# The relay stays open while stdin does, so keep the write end alive briefly.
# Capture the output first: grep -q would close the pipe and fail pipefail.
relay_output="$(docker exec "$sidecar" sh -c '{ printf "%s\n" "{\"id\":1,\"method\":\"Browser.getVersion\"}"; sleep 3; } | node /opt/agentflow/cdp-relay.mjs' 2>&1 || true)"
if [[ "$relay_output" != *'"relay":"ready"'* ]]; then
  echo "CDP relay did not report readiness: $relay_output" >&2
  exit 1
fi
echo "relay: ready, Browser.getVersion answered"

echo "== Playwright MCP =="
# file:// is blocked by the shipped MCP configuration, so serve the workspace
# over HTTP inside the sidecar and drive that instead.
docker exec -d "$sidecar" python3 -m http.server 8000 --directory /workspace
sleep 2
docker exec "$sidecar" node -e '
const url = "http://127.0.0.1:8931/mcp";
const base = {"content-type":"application/json","accept":"application/json, text/event-stream"};
async function rpc(body, sid) {
  const headers = Object.assign({}, base);
  if (sid) headers["mcp-session-id"] = sid;
  const res = await fetch(url, {method:"POST", headers, body: JSON.stringify(body)});
  return {status: res.status, sid: res.headers.get("mcp-session-id"), text: await res.text()};
}
function payload(text) {
  const line = text.split("\n").find((l) => l.startsWith("data:"));
  return JSON.parse(line ? line.slice(5).trim() : text);
}
(async () => {
  const init = await rpc({jsonrpc:"2.0",id:1,method:"initialize",params:{protocolVersion:"2024-11-05",capabilities:{},clientInfo:{name:"smoke",version:"1"}}});
  if (init.status !== 200) throw new Error("initialize status " + init.status + ": " + init.text.slice(0, 200));
  const sid = init.sid;
  console.log("server:", payload(init.text).result.serverInfo.name);
  await rpc({jsonrpc:"2.0",method:"notifications/initialized"}, sid);
  const tools = payload((await rpc({jsonrpc:"2.0",id:2,method:"tools/list"}, sid)).text).result.tools.map((t) => t.name);
  if (!tools.includes("browser_navigate") || !tools.includes("browser_snapshot")) {
    throw new Error("browser tools missing: " + tools.join(","));
  }
  console.log("tools:", tools.length);
  const nav = await rpc({jsonrpc:"2.0",id:3,method:"tools/call",params:{name:"browser_navigate",arguments:{url:"http://127.0.0.1:8000/index.html"}}}, sid);
  const navText = JSON.stringify(payload(nav.text).result);
  if (!navText.includes("loopforge smoke") && !navText.includes("browser ok")) {
    throw new Error("navigate failed: " + navText.slice(0, 300));
  }
  console.log("navigate: workspace page loaded");
  const snap = JSON.stringify(payload((await rpc({jsonrpc:"2.0",id:4,method:"tools/call",params:{name:"browser_snapshot",arguments:{}}}, sid)).text).result);
  if (!snap.includes("browser ok")) throw new Error("snapshot missing page content: " + snap.slice(0, 300));
  console.log("snapshot: page content visible through Chromium");
})().catch((err) => { console.error("MCP check failed:", err.message); process.exit(1); });
'

echo "Browser image checks passed for $image."
