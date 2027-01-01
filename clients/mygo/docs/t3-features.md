# mygo-t3: feature map (current client -> T3 Code visual language, koto semantics)

Base: jpzk/koto develop @ 031765d, clients/mygo. T3 Code is the visual language (dark, 3
columns, sidebar list, bubbles, pill composer, mobile list + thread + tab bar), not a literal
copy: labels and shapes follow koto. Breakpoint moves from 700 to 900 DIPs (zoomed content
width). "D" = desktop (>= 900, 3 columns), "M" = mobile (< 900).
Concept map (T3 -> koto, as shown on screen): thread -> session ("Sessions" title);
project badge -> group badge; machine -> the group's VM;
Lineage -> "Goals" of the session; Approval chip -> "Decision N" (pending operator
decision: open tool approvals, Session.Pending); project list -> the tree of groups.


## 0. Status rule (one rule; shell/state.go, TestStatusRule)

Every session has three independent states, always labelled by name:
- VM: "VM running" / "VM stopped" (its group's VM, Group.Running).
- turn: "turn running" / "turn idle" (this session's own turn: daemon activity names the
  session, or the chat's turn state is running).
- goal: "goal running" (a goal this session set is planning/running, or its goal-<name>
  session's turn runs).
Plus "decision N": N tool calls wait for the operator.
A stopped VM runs nothing: the daemon pauses its running/planning goals on stop
(goalPauseOnStop, PausedReason "stopped") and its jobs die with the VM, so turn and goal
read idle; a stale "running" goal/job status that raced the stop is drawn "VM stopped".
The mock follows the daemon: stopped builder has goal mygo-web "paused", job "orphaned".
Working iff VM running and (turn running or goal running or decision pending); a search lists
those first (the tree has its own order, DESIGN.md).
One status, same priority everywhere (rows: rowStatus, headers: statusText):
decision N > "VM stopped" or provider "retrying" > running turn with its clock > running
goal > unread (rows only) > age. A header says "idle · 3m" where a row says "3m". The right
panel shows the VM (card title), the turn (row "turn") and the goals ("Goals · N
running") apart.

## 0a. What left the session row (layout rework), and where it lives now

The row is two lines with one status (docs/DESIGN.md). Nothing left the app
(TestMovedItemsKept, TestCountTags, TestRowStatusPriority).

- group, printed twice (line 1 and in the path) -> the row above; panel card title
- path `group/session` -> line 2 of a search result; in the tree only the session; tooltip and panel row "session" always
- model, effort -> line 2; panel row "model"
- "VM stopped" -> once, on the group's row (coral); a session's tooltip; panel card, right of the group
- unread pill -> the one status (lavender dot and count) when nothing outranks it; always a bold title and a line in the tooltip
- "goal running" pill -> the one status, green dot and "goal"; the goal's own row under the session; header "goal running"; panel "N running"
- turn clock pill, second spinner -> the one status: one spinner and the clock
- age under a higher status -> tooltip "last message 3m ago"; panel row "turn" ("idle, last message 3m ago")
- provider retry (only a clock colour before) -> the one status "retrying" (coral); header; phase in the live line, tooltip and panel row "turn"
- mode pill -> a letter at the end of line 2, Y, C or P; the word in the tooltip and the panel row "mode"
- agent icon -> panel row "model", before the name
- goal count -> tooltip ("3 goals"); panel "Goals" lists them all (jobs are hidden, showJobs)
- check icon (settled) -> gone with the buckets; the status says it
- "Goals N" heading and its fold -> the chevron at the end of the row's second line, same fold state

Also moved: the header's group name (row, panel; in the header while the
sidebar is hidden, always on the phone), the header's spinner and phase detail
(live line in the chat, panel row "turn"), tok/s with its sparkline and the
fleet's sum (Usage card, "Output"; phone also the Stats tab), the phone header's
session name (panel row "session"), the panel's "vm" row (it repeated the card
title) and "goal" row (the "Goals" list under it).
Background jobs show nowhere for now (`showJobs` in shell/tree.go).

## 1. Session list / navigation

- Session list: a tree, group > session > goal > job (DESIGN.md, "The tree"). It replaces the
  Working / Settled buckets and the "All groups" filter: a folded group is out of the way and
  still shows what waits in it.
  D: left sidebar (300px). M: "Sessions" list screen (chats tab), same rows.
- Row line 1: title (latest prompt, else bridge title, else session name; a default session
  without messages goes by its group) and one status (section 0, TestRowStatusPriority).
- Row line 2: session, model, effort, and the permission mode as a letter, Y, C or P
  (TestModeLetter). What else the row had: section 0a.
- Goals under what started them; a goal opens its goal-<name> session, on the phone too
  (TestGoalRowOpensGoal). Folds: TestFoldEveryLevel. Rows come folded: TestFreshShowsGroupsOnly. No jobs: TestNoJobAnywhere.
- New session: "+" on the group's row. Delete session: header menu (D), panel (D), context
  sheet (M). TestCreateSession, TestDeleteSession, TestDeleteBlocked.
- Clear session: same places, also for default sessions and main. TestClearSession,
  TestClearBlocked, TestClearSecondStepFails.
- Configure group (the TUI's ctrl+e): same places as delete. All ten fields of the TUI;
  its MCP plan (alt+m) is not here. TestGroupFormSendsChanges, TestGroupFormFits.
- No arrow keys in the tree: the list never had them; ctrl+o walks the sessions.
- Search (title/ref; flat list while searching)  D: sidebar "Search" field. M: search
  button in the title row toggles the field; closing it clears the query.
- ctrl+o next session  -> unchanged (TestCtrlONextSession).
- Mobile list <-> thread navigation (OpenChat / Back)  M: card opens the thread screen, round
  back button returns. Layout names unchanged.
- Mobile drag-to-scroll + fling (dragScroll) -> unchanged (TestMobileTreeDrag).

## 2. Thread (chat) view

- Header  D: title, then one status (group too while the sidebar is hidden). M: title over
  "group · status".
- Messages: user = right bubble, assistant = markdown text, system = muted text
  D/M: as T3; M shows the time under user bubbles (Msg.TS).
- Markdown-lite (bold, inline code, fenced code box) -> unchanged.
- Links: URLs (confirm modal then window.open), workspace paths (file viewer via /file)
  -> unchanged; D viewer modal, M viewer full screen ("mobile-viewer").
- Tool calls folded per turn "Worked for 20s · N tool calls" -> unchanged (T3 shape already).
- Streaming cursor on the running assistant message -> unchanged.
- Live line "spinner phase · clocks (detail) Stop" while a turn runs -> unchanged.
- Header status of the SELECTED session (section 0)  D: beside the title. M: in the thread sub
  line. tok/s, its sparkline and the fleet sum: Usage card, "Output", M also the Stats tab, by group.
- Images: thumbnails in user bubbles (click opens viewer) -> unchanged.
- Auto-follow log end, keep position when scrolled up -> unchanged.
- Error text (errText)  D: error line above the composer (was not shown on desktop before,
  fixed; TestDesktopErrorLine). M: unchanged.

## 3. Composer

- Draft, Enter sends, Shift+Enter newline, IME-safe, steers while running
  D: big rounded box pinned bottom, "Ask anything" ("Steer the running turn" while running).
  M: pill composer. No "@ files, $ skills, / commands" text: koto has no completion.
- Attach image (paperclip; phone file/camera menu), drag-and-drop, chip with size + Remove,
  an image sent while a turn runs is queued  D: paperclip bottom-left in the box. M: "+" left in the pill.
- Model label (Group.Model)  D/M: right side, read only; the group's form changes it.
- Send / Steer round button, Interrupt (stop) while running  D/M: right end.
- Usage line (context, plus what is at 80% or more)  D/M: under the composer
  (koto-only; c78cda2 put it there on purpose); every number is in the Usage card.

## 4. Right panel (desktop, toggleable) / mobile equivalent

- Context card (T3 machine card): group and its VM, session, turn, model, mode, pending
  decisions. Usage card under it: context, limits, VM with its root filesystem, output. No branch/commit/changes/open-in-editor (no git data in koto).
- "Goals · N running" (T3 Lineage): the session's goals (status, i/max, opens the goal
  session). No per-child elapsed time (pending operator).
- Panel starts hidden (chat keeps the width). D: top bar icons [inbox] [terminal] [context
  panel] (TestRightPanelToggle). M: thread action pill [terminal] [inbox] [Context] -> full
  screen sheet with the same content (TestMobileThread).

## 5. Global actions

- Operator inbox (approvals Allow/Deny, asks with options + typed answer + Decline, goal plan
  Approve/Re-plan with a comment, notes; filter by group; count badge)  D: top bar inbox icon, a view in the center column. M: inbox button
  in the "Sessions" title row and in the thread action pill, a full screen view with Back.
- Shared terminal (tmux attach, fit, keyboard incl. ctrl keys, Reattach, phone key row, split
  drag)  D: top bar terminal icon, opens below the chat. M: action pill terminal button.
- Sidebar hide/show  D: collapse icon next to "koto web", show icon in the top bar.
- Connection state + log out  D: sidebar footer [dot + state] [log out icon]. M: Settings tab
  (connection, Log out, zoom hint text); moved off the old list footer.
- Stats (NEW tab, T3 stats)  M: Stats tab = a card for all groups (tok/s, limits, host), a menu, and a
  short card per group or the picked one in full (`statsview.go`, DESIGN.md "Stats"). While it shows the
  bridge sends all of them in one message every 3 s (`stats_watch`, `fleet`). A number without a
  new value for 15 s, or from before a lost connection, says "old". D: the usage card in the right
  panel (M: also the context sheet). Under the composer one line: "76% context", plus at most
  two metrics at 80% or more (TestUsageLine); it opens the panel. On the phone the line also has
  the VM: "40% context · cpu 12% · memory 38% · disk 72%". What is not known is left out, a full
  line shortens the names before a number goes, the cpu first (TestStatsLineNarrow, 320 px). The
  bridge asks the daemon for the open session's numbers only while its chat is on screen and the
  page visible (`stats_hold`, `stats_live`).
- Mobile tab bar (T3 floating pill)  M: Chats / Stats / Settings (TestMobileTabs). No branches
  tab (no git in koto).
- Zoom: ctrl/cmd + - 0, ctrl+wheel/pinch, persisted. No on-screen control (removed on purpose
  in 342f875, TestZoomNoControl).

## 6. Login / PWA / platform (unchanged)

- One-time code login (POST /auth): one field for 6 hex digits, fits 320 px (TestLoginTypePasteNarrow);
  connecting screen -> theme only.
- PWA manifest, service worker, icons, standalone -> unchanged.
- e2e hooks (window.__kotoState / __kotoE2E, Snapshot incl. Layout()) -> kept; Layout names
  stay "desktop" / "mobile-tree" / "mobile-chat" / "mobile-viewer".

## CONFLICT / omitted

T3-only, no koto concept -> dropped, no placeholders:
- git branch / commit / changes / open in editor / setup worktree, branches tab.
- Snoozed bucket, "All environments" pill, "Select" bulk actions, new-folder icon.
- Mic button; "@ files, $ skills, / commands" completion hint.

Pending operator answer -> omitted for now, layout slots left easy to add:
1. Copy under the user message: no clipboard path in the client (slot: the M time row).
2. Model switch: contract is read-only (slot: the model label in the composer).
3. Per-child elapsed time in "Goals": goals carry no start time (slot: the row's
   right side, now status + i/max).
