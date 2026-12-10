/**
 * GoFastr primitives extension for Oh My Pi (omp).
 *
 * Bridges omp's tool_result and session_stop lifecycle events to the same
 * `go run ./cmd/primitives hook` and `go run ./cmd/primitives stop`
 * commands used by Claude Code, Codex, and Antigravity.
 */
import { execFile } from "node:child_process";

const MUTATING_TOOLS = new Set(["edit", "write", "bash", "ast_edit"]);

interface HookCtx {
  cwd: string;
  sessionManager: { getSessionId: () => string };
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

export default function primitivesExtension(pi: ExtensionAPI): void {
  pi.setLabel?.("GoFastr Primitives");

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
    if (!raw) return;
    try {
      const parsed = JSON.parse(raw) as {
        hookSpecificOutput?: { additionalContext?: string };
      };
      const additionalContext = parsed.hookSpecificOutput?.additionalContext;
      if (additionalContext) {
        return { additionalContext };
      }
    } catch {
      // Fail open on unparseable hook output.
    }
  });

  pi.on("session_stop", async (event: SessionStopEvent, ctx: HookCtx) => {
    if (event.stop_hook_active) return;
    const raw = await runPrimitives(
      ctx.cwd,
      "stop",
      {
        hook_event_name: "Stop",
        session_id: event.session_id || ctx.sessionManager.getSessionId(),
        stop_hook_active: event.stop_hook_active,
      },
      420_000,
      event.signal,
    );
    if (!raw) return;
    try {
      const parsed = JSON.parse(raw) as { decision?: string; reason?: string };
      if (parsed.decision === "block" && parsed.reason) {
        return { decision: "block" as const, reason: parsed.reason };
      }
    } catch {
      // Fail open on unparseable hook output.
    }
  });
}
