// agent-kanban @mention watcher for opencode (v2 plugin API).
// Install: copy or symlink to ~/.config/opencode/plugins/kanban-watch.js (or a project's .opencode/plugins/).
// Each board comment that mentions @opencode (AGENT_KANBAN_AGENT) or @agent, on this folder's project,
// is sent as a prompt to the session last used here. Needs `agent-kanban` on PATH and the board server running.
import { spawn } from "node:child_process";
import { createInterface } from "node:readline";

const AGENT = process.env.AGENT_KANBAN_AGENT || "opencode";

export default {
  id: "agent-kanban.watch",
  setup(ctx) {
    const dir = ctx.location.directory;
    const children = new Set();
    let last; // root session most recently run or selected in this location
    const stop = new AbortController();
    void (async () => {
      try {
        for await (const e of ctx.event.subscribe({ signal: stop.signal })) {
          const d = e.data ?? {};
          if (e.type === "session.created" && d.info?.parentID) children.add(d.info.id);
          if (["session.execution.started", "tui.session.select"].includes(e.type) && d.sessionID && !children.has(d.sessionID)) last = d.sessionID;
        }
      } catch {} // aborted on unload
    })();

    const target = async () => {
      if (last) return last;
      const page = await ctx.session.list({ directory: dir, parentID: "null", order: "desc", limit: "1" });
      return page?.data?.[0]?.id;
    };

    const proc = spawn("agent-kanban", ["watch", "--agent", AGENT], { cwd: dir, stdio: ["ignore", "pipe", "ignore"] });
    proc.on("error", () => {}); // agent-kanban not installed: stay quiet
    createInterface({ input: proc.stdout }).on("line", async (line) => {
      try {
        const sessionID = await target();
        if (!sessionID) return;
        await ctx.session.prompt({
          sessionID,
          delivery: "queue",
          text: `Board comment for you: ${line}\nIf it names you, or you are working on the task, one of its sub-tasks, or a task in the story, read it (get_task; get_plan when it quotes a plan passage; get_story when the id is a story's), do what the comment asks, and reply in its thread with reply_to; don't take over a task assigned to someone else. Otherwise ignore it.`,
        });
      } catch (err) {
        console.error("agent-kanban watch:", err);
      }
    });

    return () => {
      stop.abort();
      proc.kill();
    };
  },
};
