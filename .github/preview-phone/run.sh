#!/usr/bin/env bash
set -euo pipefail
umask 077
src="$PWD"
r="$RUNNER_TEMP/phone-preview"
mkdir -p "$r/bin" "$r/demo" "$r/tunnel-state"
export PATH="$r/bin:$PATH"
export GOFLAGS=-buildvcs=false CGO_ENABLED=0 GOFASTR_ISOLATION=off
go build -o "$r/bin/gofastr" ./cmd/gofastr
curl -fsSL --retry 2 https://api.github.com/repos/cloudflare/cloudflared/releases/tags/2026.12.0 > "$r/release.json"
readarray -t asset < <(python3 - "$r/release.json" <<'PY'
import json,sys
a=next(a for a in json.load(open(sys.argv[1]))["assets"] if a["name"]=="cloudflared-linux-amd64")
assert a["browser_download_url"]=="https://github.com/cloudflare/cloudflared/releases/download/2026.12.0/cloudflared-linux-amd64"
assert a["digest"].startswith("sha256:")
print(a["browser_download_url"])
print(a["digest"].split(":")[1])
PY
)
curl -fsSL --retry 2 "$(printf '%s\n' "${asset[0]}")" -o "$r/bin/cloudflared"
printf '%s  %s\n' "${asset[1]}" "$r/bin/cloudflared" | sha256sum -c -
chmod 700 "$r/bin/cloudflared"
chrome=$(command -v google-chrome || command -v chromium)
"$chrome" --version
npm install --silent --no-audit --no-fund --prefix "$r/browser" playwright-core@1.57.0
cd "$r"
gofastr init demo-app > "$r/init.log" 2>&1
cd demo-app
go mod edit -require github.com/DonaldMurillo/gofastr@v0.0.0 -replace "github.com/DonaldMurillo/gofastr=$src"
go mod tidy
printf 'DATABASE_URL=file:demo.db\nJWT_SECRET=%s\nGOFASTR_SECRET=%s\n' "$(openssl rand -hex 32)" "$(openssl rand -hex 32)" > .env
export TMPDIR="$r/tunnel-state"
cd "$r/demo-app"
nohup timeout 27m gofastr dev --addr=127.0.0.1:19482 --share=cloudflare --share-routes=/login,/register,/auth/login,/auth/register,/api/posts --json > "$r/ready.json" 2>"$r/preview.log" </dev/null &
pid=$!
printf '%s\n' "$pid" > "$r/preview.pid"
trap 'kill "$pid" 2>/dev/null || true' ERR
for i in $(seq 1 100); do
  [ ! -s "$r/ready.json" ] || break
  if ! kill -0 "$pid" 2>/dev/null; then
    if grep -q 'Quick Tunnel not ready' "$r/preview.log"; then echo 'Tunnel readiness timed out';
    elif grep -q 'before publishing a Quick Tunnel' "$r/preview.log"; then echo 'Tunnel exited before issuing a URL';
    else echo 'Preview process exited before readiness'; fi
    exit 1
  fi
  sleep 1
done
test -s "$r/ready.json"
url=$(python3 - "$r/ready.json" <<'PY'
import json,re,sys
d=json.load(open(sys.argv[1]))
assert d['status']=='ready'
url=d['urls'][0]
assert re.fullmatch(r'https://[a-z0-9-]+\.trycloudflare\.com',url)
print(url)
PY
)
pinfile=$(find "$r/tunnel-state" -type f -name pairing-code -print -quit)
test -n "$pinfile"
pin=$(cat "$pinfile")
test -n "$pin"
email='phone-demo@example.test'
password="$(openssl rand -hex 12)Aa9!"
export DEMO_URL="$url" DEMO_PIN="$pin" DEMO_EMAIL="$email" DEMO_PASSWORD="$password" DEMO_CHROME="$chrome"
export NODE_PATH="$r/browser/node_modules"
if node "$src/.github/preview-phone/verify.cjs"; then
  verification=full
else
  code=$?
  [ "$code" = 2 ] || exit "$code"
  verification=pairing-only
fi
printf '%s\n' "$url" "$pin" "$email" "$password" "$(date -u -d '+18 minutes' +%Y-%m-%dT%H:%M:%SZ)" "$verification" |
  openssl pkeyutl -encrypt -pubin -inkey "$src/.github/preview-phone/receipt.pub" -pkeyopt rsa_padding_mode:oaep -pkeyopt rsa_oaep_md:sha256 -out "$r/receipt.enc"
echo "Live verification: $verification; encrypted receipt ready."
