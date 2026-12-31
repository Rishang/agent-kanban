// agent-kanban @mention watcher for pi.
// Install: copy or symlink to ~/.pi/agent/extensions/kanban-watch.ts (or a project's .pi/extensions/).
// Each board comment that mentions @pi (AGENT_KANBAN_AGENT) or @agent, on this folder's project,
// starts a turn in the session. Needs `agent-kanban` on PATH and the board server running.
// @ts-nocheck
import { spawn } from "node:child_process";
import { createInterface } from "node:readline";

const AGENT = process.env.AGENT_KANBAN_AGENT || "pi";

export default function (pi) {
  let proc;
  pi.on("session_start", (_event, ctx) => {
    if (proc) return;
    proc = spawn("agent-kanban", ["watch", "--agent", AGENT], { cwd: ctx.cwd, stdio: ["ignore", "pipe", "ignore"] });
    proc.on("error", () => (proc = undefined)); // agent-kanban not installed: stay quiet
    createInterface({ input: proc.stdout }).on("line", (line) =>
      pi.sendMessage(
        {
          customType: "agent-kanban-comment",
          content: `Board comment for you: ${line}\nIf it names you, or you are working on the task, one of its sub-tasks, or a task in the story, read it (get_task; get_plan when it quotes a plan passage; get_story when the id is a story's), do what the comment asks, and reply in its thread with reply_to; don't take over a task assigned to someone else. Otherwise ignore it.`,
          display: true,
        },
        { triggerTurn: true, deliverAs: "followUp" },
      ),
    );
  });
  pi.on("session_shutdown", () => {
    proc?.kill();
    proc = undefined;
  });
}
