# Story hierarchy in Linear, Jira and ClickUp

How three trackers model "story", parent/child work and attached specs, and what that means for the open questions in [issue #25](https://github.com/Rishang/agent-kanban/issues/25) (a story is the parent of plans; each plan has exactly one story).

Sources are official docs only. Where a primary source is silent, the text says so. A claim without a URL is our own reading.

## Summary

None of the three has our shape (a parent that owns versioned, human-approved plan documents). All three link documents to work items loosely, and none enforces "one parent per document".

- **Linear** has no story type. Issues have sub-issues. Projects hold issues and hold documents.
- **Jira** has a Story work type under Epic. Parent/child is a general work item relationship.
- **ClickUp** has tasks, subtasks and custom task types. Docs link to tasks through relationships.

## 1. Hierarchy

### Linear

- The unit of work is the issue ([Concepts](https://linear.app/docs/conceptual-model)). There is no story type.
- Sub-issues split an issue "too large to be a single issue but too small to be a project". Sub-issues inherit team, priority and project from the parent. Labels are not inherited ([Parent and sub-issues](https://linear.app/docs/parent-and-sub-issues)).
- A project groups issues around an outcome. An issue belongs to at most one project ([Projects](https://linear.app/docs/projects)).
- Initiatives sit above projects and can contain sub-initiatives ([Initiatives](https://linear.app/docs/initiatives)).
- The docs state no depth limit for sub-issues. They state a limit of 5 levels for nested documents ([Documents](https://linear.app/docs/project-documents)).

### Jira

- Story is a default work type in software spaces. It is described as "the smallest unit of work that needs to be done". Epic is the default parent type ([Work types](https://support.atlassian.com/jira-cloud-administration/docs/what-are-issue-types/)).
- Default hierarchy: Epic, then Story/Task/Bug, then Subtask. Any work type can be parent or child except a subtask, which can only be a child. Premium and Enterprise can add levels ([Work types](https://support.atlassian.com/jira-cloud-administration/docs/what-are-issue-types/)).
- A work item can have only one parent ([Manage epics, team-managed](https://support.atlassian.com/jira-software-cloud/docs/manage-epics-in-team-managed-projects/)).
- A work item shows at most 500 child work items. Past that, children are viewed through search ([Work types](https://support.atlassian.com/jira-cloud-administration/docs/what-are-issue-types/)).

### ClickUp

- The core hierarchy is Workspace, Space, Folder, List, Task ([Intro to the Hierarchy](https://help.clickup.com/hc/en-us/articles/13856392825367-Intro-to-the-Hierarchy)). I could not fetch this page. The search snippet confirms it exists but not the full level list.
- Subtasks and nested subtasks hang under a task, up to 1,000 per task ([Intro to subtasks](https://help.clickup.com/hc/en-us/articles/6309825777943-Intro-to-subtasks)).
- "Story" is not built in. Custom task types let a workspace define its own types ([Custom task types](https://help.clickup.com/hc/en-us/articles/17564381376919-Custom-task-types)). Milestone is a built-in custom type used "to organize and track progress on your epics" ([Milestones](https://help.clickup.com/hc/en-us/articles/6304458574615-Milestones)).

## 2. Attached spec / plan / document

| | Attach a document | One or many |
|---|---|---|
| Linear | Documents live on a project, initiative or team, or are created from an issue's menu. Documents can be mentioned in issues with `@` ([Documents](https://linear.app/docs/project-documents), [Projects](https://linear.app/docs/projects)). | Many. A project's Resources section holds any number of documents and links. |
| Jira | Link a Confluence page to a work item. A page stays linked after it moves or is renamed ([Atlassian learning](https://learning.atlassian.com/learning/course/explore-jira-confluence-integration/lesson/link-confluence-page-to-jira-ticket)). The Data Center docs describe linking a spec to an epic ([DC docs](https://confluence.atlassian.com/jirasoftwareserver0912/linking-a-confluence-page-to-an-epic-1346049060.html)). | Many. Links are not exclusive, so a page can be linked from several work items. |
| ClickUp | Relate a Doc to a task from the task's Relationships section ([Relate Docs from tasks](https://help.clickup.com/hc/en-us/articles/34301095117207-Relate-Docs-from-tasks)). | Many, both directions. |

The Jira DC page is for the self-hosted product. I did not find the equivalent Cloud page in the official docs I fetched.

Versioning exists in all three, but at the document level only: Linear has version history on documents ([Documents](https://linear.app/docs/project-documents)), and ClickUp has page history ([Intro to Docs](https://help.clickup.com/hc/en-us/articles/6328174371351-Intro-to-Docs)). None makes the document a child entity of a work item with its own lifecycle.

## 3. Status: derived or set by hand

- **Linear, project.** Set by hand from a status list, workspace-wide or per team ([Project status](https://linear.app/docs/project-status)). Initiative status is also set by hand ([Initiatives](https://linear.app/docs/initiatives)).
- **Linear, parent issue.** Optional per-team automation: parent auto-close when all sub-issues are done, and sub-issue auto-close when the parent is done ([Parent and sub-issues](https://linear.app/docs/parent-and-sub-issues)). Both are off unless a team turns them on.
- **Jira.** The Epic Report derives To Do and Done from the board's column mapping ([Epic report](https://support.atlassian.com/jira-software-cloud/docs/view-and-understand-the-epic-report/)). Marking an epic "Done" sets the Epic Status field but changes neither the epic's workflow Status nor its children ([Manage epics, scrum](https://support.atlassian.com/jira-software-cloud/docs/manage-epics-in-a-scrum-project/)). So progress is derived and shown, while status is set by hand.
- **ClickUp.** Statuses come from the List, Folder or Space and fall into the groups Not Started, Active, Done and Closed ([Manage task statuses](https://help.clickup.com/hc/en-us/articles/6309452618647-Manage-task-statuses)). I found no official help page describing parent-from-subtask roll-up. ClickUp's own feedback board shows users asking for it ([feedback](https://feedback.clickup.com/feature-requests/p/parent-task-status-rollup-from-subtasks-auto-close-auto-open)). That is a user request, not documentation.

## 4. Delete behaviour for a parent

- **Linear.** Deleted issues, projects and documents go to a "Recently deleted" area for 30 days and can be restored ([Delete and archive issues](https://linear.app/docs/delete-archive-issues), [Projects](https://linear.app/docs/projects)). The pages I fetched do not say what happens to the children of a deleted parent.
- **Jira.** The REST API refuses to delete an issue that has subtasks unless `deleteSubtasks` is set ([Jira REST v3, Delete issue](https://developer.atlassian.com/cloud/jira/platform/rest/v3/api-group-issues/)). That rule covers subtasks only. For an epic's child stories, a community answer says only the epic is deleted and the stories remain ([Atlassian Community](https://community.atlassian.com/t5/Jira-questions/On-deleting-an-epic-will-stories-underneath-get-deleted-as-well/qaq-p/1602777)). That is a user answer, not official docs. Removing a child from its parent never deletes the child ([Manage epics, team-managed](https://support.atlassian.com/jira-software-cloud/docs/manage-epics-in-team-managed-projects/)).
- **ClickUp.** I found no official page on deleting a parent task. A Docs view is the exception: deleting a Doc view also deletes its Doc ([Intro to Docs](https://help.clickup.com/hc/en-us/articles/6328174371351-Intro-to-Docs)).

## 5. Where it appears in the UI

- **Linear.** Projects appear in list, board or timeline views per team and across the workspace ([Projects](https://linear.app/docs/projects)). Sub-issues can be shown or hidden in views and filtered to top-level only ([Parent and sub-issues](https://linear.app/docs/parent-and-sub-issues)).
- **Jira.** The backlog has an Epic panel for adding, filtering and removing children. Epics also appear on the timeline ([Manage epics, scrum](https://support.atlassian.com/jira-software-cloud/docs/manage-epics-in-a-scrum-project/), [Manage epics, team-managed](https://support.atlassian.com/jira-software-cloud/docs/manage-epics-in-team-managed-projects/)).
- **ClickUp.** Subtasks display collapsed, expanded or as separate tasks in List, Board and Team views. Filtering subtasks requires "as separate tasks" ([Intro to subtasks](https://help.clickup.com/hc/en-us/articles/6309825777943-Intro-to-subtasks)).

Common pattern: the parent appears in its own panel or view, and children stay in the normal columns.

## 6. Approval and review workflows for specs

- **Linear.** Documents have inline comments that can be resolved, subscriptions and version history. There is no approval state ([Documents](https://linear.app/docs/project-documents)).
- **Jira.** Documents are Confluence pages. No approval step appeared in the Jira docs I fetched. I did not research Confluence page approvals or Jira Service Management approvals, so I make no claim about them.
- **ClickUp.** A Doc can be marked as a wiki to flag it as the source of truth ([Create a wiki](https://help.clickup.com/hc/en-us/articles/22082137400471-Create-a-wiki)). Doc comments can be used for feedback and approval ([Intro to Docs](https://help.clickup.com/hc/en-us/articles/6328174371351-Intro-to-Docs)). That is informal. There is no enforced state machine.

Our human-only approval lifecycle (draft, awaiting, approved, implemented) has no counterpart in these docs. It is our own feature, so no peer pattern constrains it.

## Where we match and where we differ

| Aspect | Peers | Our proposal | Verdict |
|---|---|---|---|
| Distinct "story" type | Jira only. Linear has none. ClickUp uses custom types. | Story is a new entity. | Differ, acceptable |
| Parent holds many documents | All three | A story holds 1..N plans | Match |
| Document has one parent | Not enforced. Documents are linked from many places. | Plan has exactly one story | Differ, stricter |
| Document lifecycle | Version history only | Versioned, with an approval lifecycle | Differ, ours is richer |
| Parent status | Set by hand. Progress is derived (Jira) or opt-in automation (Linear). | Open (Q3) | See Q3 |
| Delete parent | Children are kept or restorable | Open (Q4) | See Q4 |
| Where parents show | Own panel or view | Open (Q5) | See Q5 |
| Parent depth | Jira 3 levels by default. Linear and ClickUp allow nesting. | Story, then plan | Match, flat |

## Recommendations for the open questions in #25

**Q1. Cardinality.** Do not enforce a per-story `single | multiple` setting. All three peers let a parent hold any number of documents, and none restricts the count. Allow 1..N plans. The "exactly one story per plan" rule can stay, because it matches our own acceptance criteria and is a simple foreign key. Show a story with one plan the same way as one with several.

**Q2. Tasks vs stories.** Keep the task's own plan working and let a task optionally link to a story. Peers keep work items (issues, tasks) as the unit that moves through a workflow, and use the parent only to group them. Jira epic children and Linear project issues both work this way. Moving plans to stories would also force the migration the issue is worried about. Recommended order: a story groups tasks, and a plan belongs to one story. A task's single plan becomes a plan in the task's story.

**Q3. Story status.** Derive progress from plans and tasks, and allow a manual override. Jira shows epic progress from children but keeps a hand-set epic status. Linear's auto-close is opt-in per team, and project status is set by hand. So derive a displayed rollup (for example "2 of 3 plans implemented"), and store a manual status field. Do not auto-change the manual status.

**Q4. Delete behaviour.** Block deleting a story that still has plans, unless the user confirms deletion of the plans. Jira's API refuses to delete an issue with subtasks unless `deleteSubtasks` is set. Linear keeps deleted items restorable for 30 days. We have plan files in the repo and the Supabase mirror, so a hard cascade is hard to undo. Suggested: the confirmation lists the plans (as the issue already proposes), and the cascade removes plan files and mirror rows in one write. Consider a soft-delete period later. Do not choose "orphan the plans", since a plan cannot exist without a story.

**Q5. Where stories show.** Add a separate stories view, with its own list or panel, and keep cards in the normal columns. Peers show the parent in its own place (Jira's Epic panel, Linear's Projects page) and keep the children in the standard columns. A story swimlane is optional later. A story card that sits in the status columns would mix two kinds of item.

**Q6. Migration.** Auto-create one story per existing plan, with the story title copied from the task title and the task linked to it. This keeps the "every plan has a story" rule true from day one and needs no special case for old plans. The same step must run on every backend, and plan files without a story in front matter need an explicit migration. It must be idempotent, as the issue already requires for Turso and Postgres. Do not leave plans task-attached "until Q2 is settled", because that creates a second long-lived plan shape. This follows from Q2 above and is our own design call, not something the peer docs cover.

## Gaps in this research

- ClickUp's hierarchy page returned HTTP 403. Hierarchy facts rely on the subtasks and task-types pages plus a search snippet.
- No primary source found for: Linear sub-issue handling on parent delete, ClickUp parent delete, ClickUp roll-up of parent status, Confluence or Jira approvals. Community and feedback-board posts are marked as such and are not authoritative.
- Jira Atlassian Intelligence and Linear Agent features were not covered.
