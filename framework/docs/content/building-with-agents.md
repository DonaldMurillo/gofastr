# Building with agents

We designed GoFastr so a coding agent could write most of an application and one developer could still understand and maintain it. A good test of that design is to start a fresh conversation. Can another agent pick up the work from the repository and the running app alone?

Try it with the writing room from [Get started](get-started.md). Open a new session with your coding agent and ask:

> Sometimes I press **New prompt** and it looks like nothing happened. Find out why. Make sure I never get the same prompt twice in a row in a writing session. Keep my round count and minutes intact.

## Finding the cause

`gofastr init` writes `AGENTS.md` into the project, with a `CLAUDE.md` that imports it. `AGENTS.md` holds the dev loop, the rules an agent tends to break, and a table naming the battery for each common need. It points the agent to the docs bundled with the installed CLI and to each package's `agents.md` in the Go module cache, both matching the installed version. For example, `gofastr docs overview` explains how the counter and prompt work.

Run `gofastr dev` locally. An agent connected to the [development server](dev-livereload.md) through MCP can inspect the live routes with `app_routes` and config with `app_config` (plus recent logs with `log_recent` when `battery/log` is mounted). You can use those tools without exposing MCP in production. See [Agent-readiness](agent-ready.md) for production setup.

Here the button works. It sends `GET /islands/prompt`, and the handler in `prompt.go` picks one of three lines at random. It has no idea which line you’re looking at. Once you’ve drawn a prompt, the next click has a one-in-three chance of giving you the same one.

## Reviewing the change

Ask the agent to show you how the handler knows which prompt to exclude. The browser already knows which one you’re reading. It can send that choice with the request.

Run `gofastr verify` to check the [framework contracts](contracts.md). A handler that returns the same line twice is perfectly valid as far as GoFastr is concerned. Ask the agent to put the no-repeat rule in a test and run `go test ./...`. That test tells the next person or agent what you decided, even if you delete the conversation.

In the browser, set **Minutes per round** to **25**, press **+** twice and request another prompt. The text should change. The slider should still read **25** and the counter **2**.

## Common mistakes

- **Saving the last prompt in a package variable.** Now another writer’s clicks affect which choices you get. Keep the previous choice local to the writing session.
- **Testing a handful of random draws.** The original bug can pass that test. Take each prompt in turn and check that the other two are the only choices left.
