# whatnow: deleting a task

A task made by mistake (a duplicate note, a test task, a ticket added by accident) has had no way
out of the lists. Drop means "not doing it", so the task stays under Dropped for good. **Delete** is
a new item in the ⋯ menu of an open task card. It removes the task from every view, with an undo
toast.

The server already supports this. `DELETE /api/v1/tasks/{id}` soft-deletes a task in one undoable
batch, every list already omits a deleted task, and cleanup already uses the route when it folds a
note into a task with the same ticket key. The web UI had no button for it. This spec covers the
button, and it writes down the rules the server already follows for a deleted task so that a later
change can't alter them by accident.

## Behavior

- **Delete is the last item in an open card's ⋯ menu,** after Edit, Push to tomorrow, Drop, and
  Move ›. Move › shows only on cards that can move, so on the others Delete follows Drop. It shows
  wherever the card does: in today's tiers, in the unplanned tray, and in All tasks. Its text uses
  the danger colour.
- **Done and dropped cards offer no Delete.** They have no ⋯ menu. A dropped card has Restore. A
  user who wants a dropped task gone restores it, then deletes it.
- **Delete takes effect at once, with no confirmation.** The toast "Deleted: <title>" offers Undo,
  as Drop's does, and Undo is the safety net. A confirm dialog would add a click to every delete and
  teach users to dismiss it unread, while Undo already reverts the delete.
- **A delete that fails changes nothing.** The server's reason shows in an error toast with no
  Undo. One case is a task that another tab has already deleted, which answers
  `not found: task <id>` until the tab refreshes.
- **A deleted task shows in no view:** not in today's tiers, the unplanned tray, or any All tasks
  filter, All included. It never reaches the AI's context, so no plan, "what now?" pick, review, or
  chat reply names it. A task that waited on it no longer shows that it waits.
- **Deleting a must replans the day,** as dropping one does. This holds when today has a plan, today
  isn't wrapped up, and the latest plan holds the task as a must. A missing must changes what the
  day can hold, and without a replan the must tier would keep a gap. Deleting a should, a could, or
  an unplanned task doesn't replan, and every other card keeps its tier.
- **Undo restores the task as it was,** with its status, fields, refs, and blockers. It doesn't edit
  the plan. The restored task shows where the latest plan places it: in its tier when the latest
  plan holds it, and in the unplanned tray when the latest plan leaves it out. A could that waited on
  another task comes back in the could tier and still waits. A must whose replan has finished
  without it comes back in the tray, as Restore after Drop does, until the next replan or a Move.
- **A deleted task's ticket returns to pulls.** A pull treats a ticket key that only deleted tasks
  hold as a key on no task, for every ticket integration. If the source still lists the ticket, the
  next pull offers it again, unless the user has skipped it. A key that another task still holds
  stays hidden. Skip stays the way to stop seeing a ticket, so a skip after the delete holds for
  later pulls. Skipping the key at delete time would hide a ticket for good from a user who deleted
  a duplicate.

## Out of scope

Most likely to be questioned first:

1. **Delete on done and dropped cards.** They have no ⋯ menu today, and this adds none.
2. **Delete in the terminal UI.** It keeps drop (`x`) and undo (`u`).
3. **A chat tool for delete.** The chat keeps `drop_task` and `undo_last`.
4. **Deleting several tasks at once.**
5. **A hard delete or a purge.** Deleted rows stay in the database for undo and history.
6. **A trash view.** The web UI can't restore a delete once its toast has closed. The user can add
   the task again.
7. **A change to undo's conflict rule.** Undoing an earlier change to a task after its delete still
   answers 409 `conflict: task <id> changed after batch <n>`.
8. **A guard against two live tasks with one ticket key.** Undoing a delete after the user adds the
   same ticket again leaves both tasks live, and the ticket stays hidden while either is.

## Web

No route or schema changes. Hosted whatnow already sends every `/api/v1/` route to the
signed-in user's API. The planner changes only what it shows the AI: it skips a deleted task in the
latest plan and in the moves by hand, and its replan reason for a deleted must names no task.

- `web/src/lib/api.ts` gains `deleteTask(id)`, which sends `DELETE /tasks/{id}` and returns the
  mutation, beside `setStatus`.
- `TaskCard.svelte` gains a `remove()` handler, since `delete` is a reserved word. It closes the
  menu and calls `toasts.track` with the text "Deleted: <title>" and the `deleteTask` call. The
  toast offers Undo when the call returns a `batch_id`, and shows the server's text in an error
  toast when it fails.
- The card leaves when the `batch.applied` event makes the page refetch. Nothing changes locally
  before the server answers, so a failed delete leaves the card where it was.

## Testing

- **Go:** two new planner tests cover what the AI sees: the "deleted a must" case in
  `triggers_internal_test.go`, and `TestReplanDoesNotShowADeletedTaskInThePlanOrTheMoves`. Existing
  tests cover the other server rules: the delete and undo route (`TestEditStatusDeleteAndUndo`),
  lists that omit a deleted task (`TestDeletedTaskIsGone`), blockers that omit one
  (`TestListBlockersHidesDeletedTasks`), and the ticket offered again
  (`TestATicketPullOffersWhatIsntOnTheListAndWritesNothing`).
- **Playwright:** `web/e2e/today.spec.ts` covers the menu with Delete last, no dialog on click, the
  toast, the card leaving today, and Undo returning it to the should tier. It also covers a deleted
  task's absence from the All and Dropped filters, and a dropped card that shows Restore and no
  ⋯ menu.
- **No component test:** the repository has no Svelte component tests, and one menu item doesn't
  justify a new harness.
