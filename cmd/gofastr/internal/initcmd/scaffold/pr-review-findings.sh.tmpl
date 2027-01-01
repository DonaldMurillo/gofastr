#!/usr/bin/env bash
# Print all review findings on a PR and optionally gate merges (--gate).
# Fails --gate on:
#   1. Any unresolved inline review thread
#   2. Any unaddressed CHANGES_REQUESTED review on the current head (or GoFastr
#      Agent Review "Must be fixed" summary section on the current head)
#   3. Zero real review coverage when every bot review only hit a usage/size limit
#      (pass --allow-unreviewed only after an independent local/adversarial review)
set -euo pipefail

detect_repo() {
  local url
  url=$(git remote get-url origin 2>/dev/null || true)
  url="${url%.git}"
  case "$url" in
    git@github.com:*) printf '%s\n' "${url#git@github.com:}" ;;
    https://github.com/*) printf '%s\n' "${url#https://github.com/}" ;;
    ssh://git@github.com/*) printf '%s\n' "${url#ssh://git@github.com/}" ;;
    *) return 1 ;;
  esac
}

REPO="${REPO:-$(detect_repo || true)}"
: "${REPO:?set REPO=owner/name or run inside a GitHub clone}"
PR="${1:?usage: pr-review-findings.sh <pr-number> [--gate] [--allow-unreviewed]}"
shift || true

GATE=0
ALLOW_UNREVIEWED=0
for arg in "$@"; do
  case "$arg" in
    --gate) GATE=1 ;;
    --allow-unreviewed) ALLOW_UNREVIEWED=1 ;;
    *)
      echo "unknown argument: $arg" >&2
      exit 2
      ;;
  esac
done

owner="${REPO%%/*}"
name="${REPO##*/}"
head_sha=$(gh api "repos/$REPO/pulls/$PR" --jq .head.sha)

echo "== line comments (pulls/$PR/comments) =="
line_comments_json=$(gh api --paginate "repos/$REPO/pulls/$PR/comments" | jq -s 'add // []')
jq -r '.[] | "• [\(.user.login)] \(.path):\(.line // .original_line // "?")\n  \(.body | split("\n") | map(select(length > 0)) | first // "" | .[0:200])"' <<<"$line_comments_json"

echo
echo "== review bodies (pulls/$PR/reviews) =="
reviews_json=$(gh api --paginate "repos/$REPO/pulls/$PR/reviews" | jq -s 'add // []')
jq -r '.[] | select((.body | length) > 0) | "── [\(.user.login)] \(.state) \(.submitted_at)\n\(.body)"' <<<"$reviews_json"

echo
echo "== issue-level comments (issues/$PR/comments) =="
issue_comments_json=$(gh api --paginate "repos/$REPO/issues/$PR/comments" | jq -s 'add // []')
jq -r '.[] | "── [\(.user.login)] \(.created_at)\n\(.body | .[0:600])"' <<<"$issue_comments_json"

echo
echo "== thread resolution =="
threads_graphql() {
  gh api graphql --paginate -f query='
  query($owner: String!, $name: String!, $pr: Int!, $endCursor: String) {
    repository(owner: $owner, name: $name) {
      pullRequest(number: $pr) {
        reviewThreads(first: 100, after: $endCursor) {
          pageInfo { hasNextPage endCursor }
          nodes { isResolved comments(first: 1) { nodes { path line body author { login } } } }
        }
      }
    }
  }' -F owner="$owner" -F name="$name" -F pr="$PR" --jq \
  '.data.repository.pullRequest.reviewThreads.nodes[] | select(.isResolved | not) | .comments.nodes[0] as $c |
   "  ! \($c.author.login) \($c.path):\($c.line // "?"): \(($c.body // "") | gsub("[\r\n]+"; " ") | .[0:120])"'
}
threads_rest() {
  gh api --paginate "repos/$REPO/pulls/$PR/ccr/review_threads" --jq \
  '.[] | select(.resolved | not) | "  ! \(.path):\(.line // "?"): comments \(.comment_ids | map(tostring) | join(","))"'
}
if ! unresolved=$(threads_graphql 2>/dev/null); then
  unresolved=$(threads_rest)
fi
count=$(printf '%s\n' "$unresolved" | grep -c '^  ! ' || true)
echo "$count unresolved"
if [ -n "$unresolved" ]; then
  printf '%s\n' "$unresolved"
fi

# Check latest decisive review state per reviewer for unaddressed CHANGES_REQUESTED
# (COMMENTED and PENDING reviews do not clear a prior CHANGES_REQUESTED on GitHub).
cr_reviewers=$(jq -r '
  group_by(.user.login)
  | map(map(select(.state == "CHANGES_REQUESTED" or .state == "APPROVED" or .state == "DISMISSED")) | last | select(. != null and .state == "CHANGES_REQUESTED"))
  | .[] | "  ! [\(.user.login)] CHANGES_REQUESTED on \(.commit_id // "unknown" | .[0:10])"' <<<"$reviews_json")
cr_count=$(printf '%s\n' "$cr_reviewers" | grep -c '^  ! ' || true)

# Check GoFastr Agent Review bot summary comment for body-dumped "### Must be fixed" on current head.
body_mustfix=$(jq -r --arg sha "$head_sha" '
  map(select(.user.type == "Bot" and ((.body // "") | startswith("<!-- gofastr-agent-review summary -->"))))
  | last // empty
  | select((.body // "") | contains("### Must be fixed"))
  | select(($sha != "" and ((.body // "") | contains($sha))) or ((.body // "") | contains("Changes requested")))
  | "  ! GoFastr Agent Review summary lists unaddressed \"### Must be fixed\" items"' <<<"$issue_comments_json")
body_mustfix_count=$(printf '%s\n' "$body_mustfix" | grep -c '^  ! ' || true)

# Detect zero substantive review coverage when bots only posted quota/rate-limit/skip notices.
skip_re="usage limits? reached|reached your [^.\\n]*usage limits?|review limit reached|review (was )?skipped|skipped review|(you have |you've )(exceeded|hit|reached) (the |your )?(review |api )?rate limit|exceeds? (the |your )?file limit|not enough credits"
substantive_pr_reviews=$(jq -r --arg skip "$skip_re" '
  map(select(
    .state == "APPROVED" or .state == "CHANGES_REQUESTED" or
    (((.body // "") | length > 0) and (.user.type != "Bot" or ((.body // "") | test($skip; "i") | not)))
  )) | length' <<<"$reviews_json")
substantive_line_comments=$(jq -r '
  map(select((.body // "") | length > 0)) | length' <<<"$line_comments_json")
substantive_bot_summaries=$(jq -r --arg skip "$skip_re" '
  map(select(
    .user.type == "Bot" and (
      (((.body // "") | startswith("<!-- gofastr-agent-review summary -->")) and
       ((.body // "") | test("### Risk:|### Summary|<sub>Review "))) or
      (((.body // "") | test("<!-- codex-pull-request-review-summary -->|<!-- This is an auto-generated comment: summarize by coderabbit")) and
       ((.body // "") | test($skip; "i") | not))
    )
  )) | length' <<<"$issue_comments_json")
substantive_reviews=$((substantive_pr_reviews + substantive_line_comments + substantive_bot_summaries))
skipped_issue_notices=$(jq -r --arg skip "$skip_re" '
  map(select(
    .user.type == "Bot" and
    (((.body // "") | startswith("<!-- gofastr-agent-review summary -->")) | not) and
    ((.body // "") | test($skip; "i"))
  )) | length' <<<"$issue_comments_json")
skipped_review_notices=$(jq -r --arg skip "$skip_re" '
  map(select(
    .user.type == "Bot" and
    .state != "APPROVED" and .state != "CHANGES_REQUESTED" and
    ((.body // "") | test($skip; "i"))
  )) | length' <<<"$reviews_json")
skipped_bot_notices=$((skipped_issue_notices + skipped_review_notices))

if [ "$GATE" = "1" ]; then
  failed=0
  if [ "$count" != "0" ]; then
    echo
    echo "GATE: $count unresolved review thread(s); resolve or reply before merging."
    failed=1
  fi
  if [ "$cr_count" != "0" ]; then
    echo
    echo "GATE: $cr_count active CHANGES_REQUESTED review(s):"
    printf '%s\n' "$cr_reviewers"
    failed=1
  fi
  if [ "$body_mustfix_count" != "0" ]; then
    echo
    echo "GATE: review summary body still contains unaddressed must-fix findings:"
    printf '%s\n' "$body_mustfix"
    failed=1
  fi
  if [ "$ALLOW_UNREVIEWED" != "1" ] && [ "$substantive_reviews" = "0" ] && [ "$skipped_bot_notices" != "0" ]; then
    echo
    echo "GATE: all automated reviewers hit usage/size limits ($skipped_bot_notices skip notice(s)) and 0 substantive reviews exist. Run an adversarial review or pass --allow-unreviewed after verifying."
    failed=1
  fi
  if [ "$failed" != "0" ]; then
    exit 1
  fi
  echo "GATE: all review threads, review bodies, and coverage checks passed."
fi
