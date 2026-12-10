/**
 * GoFastr primitives extension for Oh My Pi (omp).
 *
 * Bridges omp's tool_result and agent_end lifecycle events to the same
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

interface ExtensionAPI {
  setLabel?: (label: string) => void;
  on: (event: string, handler: (event: never, ctx: HookCtx) => unknown) => void;
  sendMessage: (
    message: { customType: string; content: string; display: boolean },
    options?: { triggerTurn?: boolean; deliverAs?: "steer" | "followUp" },
  ) => void;
}

function runPrimitives(
  cwd: string,
  subcommand: "hook" | "stop",
  payload: Record<string, unknown>,
  timeoutMs: number,
): Promise<string> {
  return new Promise((resolve) => {
    const child = execFile(
      "go",
      ["run", "./cmd/primitives", subcommand],
      { cwd, timeout: timeoutMs, maxBuffer: 2 * 1024 * 1024 },
      (err, stdout) => {
        if (err || !stdout) {
          resolve("");
          return;
        }
        resolve(stdout.trim());
      },
    );
    child.stdin?.end(JSON.stringify(payload));
  });
}

export default function primitivesExtension(pi: ExtensionAPI): void {
  pi.setLabel?.("GoFastr Primitives");
  let stopHookActive = false;

  pi.on("before_agent_start", async () => {
    stopHookActive = false;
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

  pi.on("agent_end", async (_event: unknown, ctx: HookCtx) => {
    if (stopHookActive) return;
    const raw = await runPrimitives(
      ctx.cwd,
      "stop",
      {
        hook_event_name: "Stop",
        session_id: ctx.sessionManager.getSessionId(),
        stop_hook_active: false,
      },
      420_000,
    );
    if (!raw) return;
    try {
      const parsed = JSON.parse(raw) as { decision?: string; reason?: string };
      if (parsed.decision === "block" && parsed.reason) {
        stopHookActive = true;
        pi.sendMessage(
          {
            customType: "primitives-stop",
            content: parsed.reason,
            display: true,
          },
          { triggerTurn: true },
        );
      }
    } catch {
      // Fail open on unparseable hook output.
    }
  });
}
