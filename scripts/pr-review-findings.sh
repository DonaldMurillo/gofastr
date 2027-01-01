#!/usr/bin/env bash
# pr-review-findings.sh <pr-number> [--gate] [--allow-unreviewed]
#
# Collects EVERY review signal on a PR — line comments, review bodies
# (where findings that couldn't attach to a line hide), and issue-level
# comments — from any reviewer, human or bot. This is AGENTS.md hard
# rule 10 as a command: --paginate everywhere (an unpaginated fetch
# silently stops at the first page), and review BODIES are printed, not
# just counted.
#
# --gate exits 1 while:
#   1. any line-comment thread is unresolved
#   2. any reviewer has an active CHANGES_REQUESTED review
#   3. the latest GoFastr Agent Review summary lists unaddressed "### Must be fixed"
#   4. 0 substantive reviews cover the current head commit (whether bots hit
#      usage/rate limits or no reviewer has reviewed the latest commit yet;
#      pass --allow-unreviewed only after running an independent review)
set -euo pipefail

REPO="${GOFASTR_REPO:-DonaldMurillo/gofastr}"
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

pr_meta=$(gh api "repos/$REPO/pulls/$PR" --jq '(.head.sha // "") + "|" + (.user.login // "")' 2>/dev/null || true)
IFS='|' read -r head_sha pr_author <<<"$pr_meta"
head_short="${head_sha:0:7}"
if [ "$GATE" = "1" ] && [ -z "$head_sha" ]; then
  echo "GATE: could not determine pull request head SHA; refusing to pass blind." >&2
  exit 1
fi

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
owner="${REPO%%/*}"; name="${REPO##*/}"
# --paginate walks every page of threads (it needs $endCursor and
# pageInfo), and --jq runs once per page, so each open thread prints one
# line (newlines in its body flattened) and the count is taken over all
# of them. A failed call fails the script: the gate never passes blind.
# Claude Code cloud sessions cannot reach GraphQL; there, the same
# threads come from the REST route the session proxy serves. If both
# calls fail, the script fails.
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

# Check latest decisive review state per reviewer for active CHANGES_REQUESTED.
cr_reviewers=$(jq -r '
  group_by(.user.login)
  | map(map(select(.state == "CHANGES_REQUESTED" or .state == "APPROVED" or .state == "DISMISSED")) | last | select(. != null and .state == "CHANGES_REQUESTED"))
  | .[] | "  ! [\(.user.login)] CHANGES_REQUESTED on \(.commit_id // "unknown" | .[0:10])"' <<<"$reviews_json")
cr_count=$(printf '%s\n' "$cr_reviewers" | grep -c '^  ! ' || true)

# Check latest GoFastr Agent Review bot summary comment for body-dumped "### Must be fixed".
# Stale must-fix summaries from earlier commits remain blocking until a newer bot summary
# clears them (or --allow-unreviewed is passed explicitly after independent verification).
body_mustfix=$(jq -r --arg sha "$head_sha" --arg short "$head_short" --arg allow "$ALLOW_UNREVIEWED" '
  map(select(.user.type == "Bot" and ((.body // "") | startswith("<!-- gofastr-agent-review summary -->"))))
  | last // empty
  | select((.body // "") | contains("### Must be fixed"))
  | select($allow != "1" or ($short != "" and (((.body // "") | contains($sha)) or ((.body // "") | contains($short)))))
  | "  ! GoFastr Agent Review summary lists unaddressed \"### Must be fixed\" items"' <<<"$issue_comments_json")
body_mustfix_count=$(printf '%s\n' "$body_mustfix" | grep -c '^  ! ' || true)

# Detect zero substantive review coverage on the current head when bots only posted quota/rate-limit/skip notices.
skip_re="usage limits? reached|reached your [^.\\n]*usage limits?|review limit reached|review (was )?skipped|skipped review|(you have |you've )(exceeded|hit|reached) (the |your )?(review |api )?rate limit|exceeds? (the |your )?file limit|not enough credits"
substantive_pr_reviews=$(jq -r --arg skip "$skip_re" --arg sha "$head_sha" --arg author "$pr_author" '
  map(select(
    ($sha != "" and (.commit_id // "") == $sha) and
    ($author == "" or (.user.login // "") != $author) and (
      .state == "APPROVED" or .state == "CHANGES_REQUESTED" or
      (((.body // "") | length > 0) and (.user.type != "Bot" or ((.body // "") | test($skip; "i") | not)))
    )
  )) | length' <<<"$reviews_json")
substantive_line_comments=$(jq -r --arg sha "$head_sha" --arg author "$pr_author" '
  map(select(
    ($sha != "" and (.original_commit_id // "") == $sha) and
    ($author == "" or (.user.login // "") != $author) and
    ((.body // "") | length > 0)
  )) | length' <<<"$line_comments_json")
substantive_bot_summaries=$(jq -r --arg skip "$skip_re" --arg sha "$head_sha" --arg short "$head_short" '
  map(select(
    .user.type == "Bot" and $short != "" and (((.body // "") | contains($sha)) or ((.body // "") | contains($short))) and (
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
  if [ "$ALLOW_UNREVIEWED" != "1" ] && [ "$substantive_reviews" = "0" ]; then
    echo
    if [ "$skipped_bot_notices" != "0" ]; then
      echo "GATE: all automated reviewers hit usage/size limits ($skipped_bot_notices skip notice(s)) and 0 substantive reviews cover $head_short. Run an adversarial review or pass --allow-unreviewed after verifying."
    else
      echo "GATE: 0 substantive reviews cover current head $head_short. Wait for a review of the latest commit or pass --allow-unreviewed after verifying."
    fi
    failed=1
  fi
  if [ "$failed" != "0" ]; then
    exit 1
  fi
  echo "GATE: all review threads resolved."
fi
