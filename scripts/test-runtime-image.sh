#!/usr/bin/env bash
set -euo pipefail
image="${1:?Usage: bash scripts/test-runtime-image.sh IMAGE}"
if [[ "$(docker image inspect --format '{{ index .Config.Labels "io.loopforge.browser" }}' "$image")" != 'bundled-v1' ]]; then
  printf 'Runtime image must have io.loopforge.browser=bundled-v1.\n' >&2
  exit 1
fi
if [[ "$(docker image inspect --format '{{json .Config.Entrypoint}}' "$image")" != '["/app/bin/agentflow"]' ]]; then
  printf 'Runtime image must keep /app/bin/agentflow as its default entrypoint.\n' >&2
  exit 1
fi
docker run --rm -i --network none -e LOOPFORGE_EXPECT_CODEBUDDY --read-only --tmpfs /tmp:rw,exec,nosuid,size=128m --entrypoint sh "$image" -eu <<'CHECK'
export HOME=/tmp/home
mkdir -p "$HOME"
cd /tmp
for command in node npm git bash curl python3 rg gcc g++ make pkg-config ssh unzip chromium playwright-mcp; do
  command -v "$command" >/dev/null || { printf 'Missing sandbox tool: %s\n' "$command" >&2; exit 1; }
done
printf 'int main(void) { return 0; }\n' > check.c
printf 'int main() { return 0; }\n' > check.cpp
gcc check.c -o check-c
g++ check.cpp -o check-cpp
./check-c
./check-cpp
printf 'check:\n\t./check-c\n\t./check-cpp\n' > Makefile
make check
node -e 'if (2 + 2 !== 4) process.exit(1)'
python3 -c 'assert 2 + 2 == 4'
git --version
ssh -V
unzip -v >/dev/null
codex --version
if command -v claude >/dev/null; then printf 'Claude Code must not be bundled; it installs on first use.\n' >&2; exit 1; fi
case "${LOOPFORGE_EXPECT_CODEBUDDY:-optional}" in
  1) codebuddy --version ;;
  0) if command -v codebuddy >/dev/null; then printf 'CodeBuddy should be absent.\n' >&2; exit 1; fi ;;
  *) if command -v codebuddy >/dev/null; then codebuddy --version; fi ;;
esac
dsh --version
wecom-cli --version
chromium --version
playwright-mcp --version
node -e 'const version = require(process.argv[1]).version; if (version !== "0.0.83") throw new Error(`Expected @playwright/mcp@0.0.83, found ${version}`)' "$(npm root -g)/@playwright/mcp/package.json"
test -x /opt/agentflow/entrypoint.sh
test -s /opt/agentflow/cdp-relay.mjs
sh -n /opt/agentflow/entrypoint.sh
node --check /opt/agentflow/cdp-relay.mjs
printf 'Runtime image compatibility checks passed.\n'
CHECK
