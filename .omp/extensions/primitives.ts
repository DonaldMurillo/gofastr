/**
 * GoFastr primitives extension for Oh My Pi (omp).
 *
 * Bridges omp's tool_result and session_stop lifecycle events to the same
 * `go run ./cmd/primitives hook` and `go run ./cmd/primitives stop`
 * commands used by Claude Code, Codex, and Antigravity, and tool_call to
 * scripts/merge-gate.sh, which refuses a merge the labels do not allow. A
 * session_stop that the primitives check lets through goes on to
 * scripts/review-nudge.sh, which reminds the agent to hand a green pull
 * request to review.
 */
import { execFile } from "node:child_process";

const MUTATING_TOOLS = new Set(["edit", "write", "bash", "ast_edit"]);

interface HookCtx {
  cwd: string;
  sessionManager: { getSessionId: () => string };
}

interface ToolCallEvent {
  toolName: string;
  input: Record<string, unknown>;
}

interface ToolResultEvent {
  toolName: string;
}

interface SessionStopEvent {
  session_id: string;
  stop_hook_active: boolean;
  signal?: AbortSignal;
}

interface ExtensionAPI {
  setLabel?: (label: string) => void;
  on: (event: string, handler: (event: never, ctx: HookCtx) => unknown) => void;
}

function resolveRepoRoot(cwd: string, signal?: AbortSignal): Promise<string> {
  return new Promise((resolve) => {
    execFile(
      "git",
      ["rev-parse", "--show-toplevel"],
      { cwd, timeout: 5_000, signal },
      (err, stdout) => {
        const top = !err && stdout ? stdout.trim() : "";
        resolve(top || cwd);
      },
    );
  });
}

async function runPrimitives(
  cwd: string,
  subcommand: "hook" | "stop",
  payload: Record<string, unknown>,
  timeoutMs: number,
  signal?: AbortSignal,
): Promise<string> {
  if (signal?.aborted) return "";
  const root = await resolveRepoRoot(cwd, signal);
  if (signal?.aborted) return "";
  return new Promise((resolve) => {
    const child = execFile(
      "go",
      ["run", "./cmd/primitives", subcommand],
      { cwd: root, timeout: timeoutMs, maxBuffer: 2 * 1024 * 1024, signal },
      (err, stdout) => {
        if (err || !stdout) {
          resolve("");
          return;
        }
        resolve(stdout.trim());
      },
    );
    child.stdin?.on("error", () => {});
    child.stdin?.end(JSON.stringify(payload));
  });
}

function hookContext(raw: string): { additionalContext: string } | undefined {
  if (!raw) return undefined;
  try {
    const additionalContext = JSON.parse(raw)?.hookSpecificOutput?.additionalContext;
    if (typeof additionalContext === "string" && additionalContext) return { additionalContext };
  } catch {
    // Unparseable advice has no effect on the tool call.
  }
  return undefined;
}

async function mergeCheck(
  event: ToolCallEvent,
  cwd: string,
): Promise<{ block: true; reason: string } | { additionalContext: string } | undefined> {
  const root = await resolveRepoRoot(cwd);
  return new Promise((resolve) => {
    const child = execFile(
      "bash",
      ["scripts/merge-gate.sh"],
      { cwd: root, timeout: 120_000 },
      (err, stdout, stderr) => {
        if (err) resolve({ block: true, reason: stderr.trim() || "The merge check could not run." });
        else resolve(hookContext(stdout));
      },
    );
    child.stdin?.on("error", () => {});
    child.stdin?.end(JSON.stringify({ cwd, tool_name: event.toolName, tool_input: event.input }));
  });
}

// reviewReminder resolves to the reminder scripts/review-nudge.sh prints, or
// "" when it has none or cannot run: it reminds and never holds a session.
async function reviewReminder(
  cwd: string,
  payload: Record<string, unknown>,
  signal?: AbortSignal,
): Promise<string> {
  if (signal?.aborted) return "";
  const root = await resolveRepoRoot(cwd, signal);
  if (signal?.aborted) return "";
  return new Promise((resolve) => {
    const child = execFile(
      "bash",
      ["scripts/review-nudge.sh"],
      { cwd: root, timeout: 120_000, signal },
      (err, stdout) => resolve(err || !stdout ? "" : stdout.trim()),
    );
    child.stdin?.on("error", () => {});
    child.stdin?.end(JSON.stringify({ cwd, ...payload }));
  });
}

// blockFrom reads a Stop hook's answer. Unparseable output lets the session end.
function blockFrom(raw: string): { decision: "block"; reason: string } | undefined {
  if (!raw) return undefined;
  try {
    const parsed = JSON.parse(raw) as { decision?: string; reason?: string };
    if (parsed.decision === "block" && parsed.reason) {
      return { decision: "block", reason: parsed.reason };
    }
  } catch {
    // Fail open.
  }
  return undefined;
}

export default function primitivesExtension(pi: ExtensionAPI): void {
  pi.setLabel?.("GoFastr Primitives");

  pi.on("tool_call", async (event: ToolCallEvent, ctx: HookCtx) => {
    if (event.toolName !== "bash" && !/merge/i.test(event.toolName)) return;
    return mergeCheck(event, ctx.cwd);
  });

  pi.on("tool_result", async (event: ToolResultEvent, ctx: HookCtx) => {
    if (!MUTATING_TOOLS.has(event.toolName)) return;
    const raw = await runPrimitives(
      ctx.cwd,
      "hook",
      {
        hook_event_name: "PostToolUse",
        session_id: ctx.sessionManager.getSessionId(),
      },
      30_000,
    );
    return hookContext(raw);
  });

  pi.on("session_stop", async (event: SessionStopEvent, ctx: HookCtx) => {
    if (event.stop_hook_active) return;
    const payload = {
      hook_event_name: "Stop",
      session_id: event.session_id || ctx.sessionManager.getSessionId(),
      stop_hook_active: event.stop_hook_active,
    };
    const held = blockFrom(await runPrimitives(ctx.cwd, "stop", payload, 420_000, event.signal));
    if (held) return held;
    return blockFrom(await reviewReminder(ctx.cwd, payload, event.signal));
  });
}
