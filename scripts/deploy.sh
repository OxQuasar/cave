#!/usr/bin/env bash
# Push master, redeploy the Cave app on the VPS, and verify the live site.
#   scripts/deploy.sh            vet + unit tests, then push/redeploy/verify
#   scripts/deploy.sh --no-test  skip the local checks
# Rebuilds only the app container; the database is never touched.
set -euo pipefail

host=${CAVE_DEPLOY_HOST:-cave@cave}
dir=${CAVE_DEPLOY_DIR:-cave} # relative to the remote home
app=${CAVE_DEPLOY_APP:-https://sudocave.com}
preview=${CAVE_DEPLOY_PREVIEW:-https://preview.sudocave.com}
compose="sudo -n docker compose -f compose.prod.yaml"

cd "$(dirname "$0")/.."
step() { printf '\n== %s\n' "$*"; }
fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}
remote() { ssh -o BatchMode=yes -o ConnectTimeout=10 "$host" "cd $dir && $1"; }

[[ $(git branch --show-current) == master ]] || fail "deploy from master"
if [[ -n $(git status --porcelain --untracked-files=no) ]]; then
	echo "warning: uncommitted changes are not deployed:"
	git status --short --untracked-files=no
fi

if [[ ${1:-} != --no-test ]]; then
	step "go vet + go test"
	go vet ./...
	go test ./...
fi

step "push"
git push origin master
head=$(git rev-parse HEAD)

step "redeploy $host:~/$dir"
since=$(remote "date -u +%Y-%m-%dT%H:%M:%SZ")
remote "git pull --ff-only -q && test \"\$(git rev-parse HEAD)\" = $head && $compose up -d --build --no-deps --wait app" ||
	fail "redeploy (is the remote checkout at $head?)"

step "verify"
for _ in {1..20}; do
	curl -fsS -o /dev/null --max-time 5 "$app/" && break
	sleep 1
done
check() { # url, expected "status[ redirect]"
	local got
	got=$(curl -sS -o /dev/null --max-time 10 -w '%{http_code} %{redirect_url}' "$1") || fail "$1 unreachable"
	[[ $got == "$2"* ]] || fail "$1 -> $got, want $2"
	echo "ok  $2  $1"
}
check "$app/" 200
check "$app/directory" 200
check "$app/forum" 200
check "$app/users" 200
check "$app/about" 200
check "$app/personal" "303 $app/login"
check "$preview/live/hacker-house/" 200
check "$preview/" 404 # the preview origin serves no app routes

logs=$(remote "$compose logs --no-log-prefix --since $since app")
if grep 'level=ERROR' <<<"$logs"; then fail "errors in app logs since $since"; fi
grep 'Cave listening' <<<"$logs" || echo "app container unchanged (no new image)"
echo "deployed $(git log --oneline -1)"
