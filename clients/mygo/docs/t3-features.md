# mygo-t3: feature map (current client -> T3 Code visual language, koto semantics)

Base: jpzk/koto develop @ 031765d, clients/mygo. T3 Code is the visual language (dark, 3
columns, sidebar list, bubbles, pill composer, mobile list + thread + tab bar), not a literal
copy: labels and shapes follow koto. Breakpoint moves from 700 to 900 DIPs (zoomed content
width). "D" = desktop (>= 900, 3 columns), "M" = mobile (< 900).
Concept map (T3 -> koto, as shown on screen): thread -> session ("Sessions" title);
project badge -> group badge; "All projects" -> "All groups"; machine -> the group's VM;
Lineage -> "Goals & jobs" of the session; Approval chip -> "Decision N" (pending operator
decision: open tool approvals, Session.Pending); Working / Settled buckets by session state.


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
Bucket: Working iff VM running and (turn running or goal running or decision pending);
everything else is Settled.
One status, same priority everywhere (rows: rowStatus, headers: statusText):
decision N > "VM stopped" or provider "retrying" > running turn with its clock > running
goal > unread (rows only) > age. A header says "idle · 3m" where a row says "3m". The right
panel shows the VM (card title), the turn (row "turn") and the goals ("Goals & jobs · N
running") apart.

## 0a. What left the session row (layout rework), and where it lives now

The row is two lines with one status (docs/DESIGN.md). Nothing left the app
(TestMovedItemsKept, TestCountTags, TestRowStatusPriority).

- group, printed twice (line 1 and in the path) -> once, on line 2; panel card title
- path `group/session` -> line 2; only the group when the session name is the title already; tooltip and panel row "session" always
- model, effort -> line 2; panel row "model"
- "VM stopped" beside the group -> the one status (coral); under a decision in the tooltip; panel card, right of the group
- unread pill -> the one status (lavender dot and count) when nothing outranks it; always a bold title and a line in the tooltip
- "goal running" pill -> the one status, green dot and "goal"; the goal's own row under the session; header "goal running"; panel "N running"
- turn clock pill, second spinner -> the one status: one spinner and the clock
- age under a higher status -> tooltip "last message 3m ago"; panel row "turn" ("idle, last message 3m ago")
- provider retry (only a clock colour before) -> the one status "retrying" (coral); header; phase in the live line, tooltip and panel row "turn"
- mode pill: plan, confirm -> coloured text at the end of line 2; panel row "mode"
- mode pill: yolo (the default) -> tooltip of the row; panel row "mode"
- agent icon -> panel row "model", before the name
- goal count, job count -> tooltip ("3 goals, 2 jobs"); panel "Goals & jobs" lists them all
- check icon (settled) -> the "Settled" bucket the row is in
- "Goals N" heading and its fold -> the chevron at the end of the row's second line, same fold state

Also moved: the header's group name (row, panel; in the header while the
sidebar is hidden, always on the phone), the header's spinner and phase detail
(live line in the chat, panel row "turn"), tok/s with its sparkline and the
fleet's sum (Usage card, "Output"; phone also the Stats tab), the phone header's
session name (panel row "session"), the panel's "vm" row (it repeated the card
title) and "goal" row (the "Goals & jobs" list under it). New: running jobs show
under their session in the list; finished ones stay in the panel.

## 1. Session list / navigation

- Session list (rows; working first, then most recent; main/default leads)
  D: left sidebar (300px). M: "Sessions" list screen (chats tab), same rows.
- Row line 1: title (latest prompt, else bridge title, else session name; a default session
  without messages goes by its group) and one status (section 0, TestRowStatusPriority).
- Row line 2: group/session, model, effort, and the permission mode when it is plan or
  confirm. What else the row had: section 0a.
- Goal children under the row: spinner, i/max, status; a row opens the goal-<name> session;
  then the jobs that run. The chevron on the row folds them (TestFoldOnRow). Goal sessions
  stay hidden as rows of their own.
- Search (title/ref; flat list while searching)  D: sidebar "Search" field. M: search
  button in the title row toggles the field; closing it clears the query.
- Group filter (T3 "All projects")  D: "All groups" row under the sidebar search, same edges.
  M: same row under the title. Opens "Only <group>" options; one shared filter state so it is
  never hidden when the window crosses 900 (TestMobileGroupFilter, TestDesktopGroupFilter).
- Working / Settled counters  D/M: foldable bucket heads "Working N" / "Settled N"
  (TestBucketsFold).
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
  line. tok/s, its sparkline and the fleet sum: Usage card, "Output", M also the Stats tab.
- Images: thumbnails in user bubbles (click opens viewer) -> unchanged.
- Auto-follow log end, keep position when scrolled up -> unchanged.
- Error text (errText)  D: error line above the composer (was not shown on desktop before,
  fixed; TestDesktopErrorLine). M: unchanged.

## 3. Composer

- Draft, Enter sends, Shift+Enter newline, IME-safe, steers while running
  D: big rounded box pinned bottom, "Ask anything" ("Steer the running turn" while running).
  M: pill composer. No "@ files, $ skills, / commands" text: koto has no completion.
- Attach image (paperclip; phone file/camera menu), drag-and-drop, chip with size + Remove,
  "image cannot steer" error  D: paperclip bottom-left in the box. M: "+" left in the pill.
- Model label (Group.Model)  D/M: right side, read only (pending operator: model switch).
- Send / Steer round button, Interrupt (stop) while running  D/M: right end.
- Usage line (context, plus what is at 80% or more)  D/M: under the composer
  (koto-only; c78cda2 put it there on purpose); every number is in the Usage card.

## 4. Right panel (desktop, toggleable) / mobile equivalent

- Context card (T3 machine card): group and its VM, session, turn, model, mode, pending
  decisions. Usage card under it: context, limits, VM, output. No branch/commit/changes/open-in-editor (no git data in koto).
- "Goals & jobs · N running" (T3 Lineage): the session's goals (status, i/max, opens the goal
  session) and jobs (id, status, cmd tooltip). No per-child elapsed time (pending operator).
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
- Stats (NEW tab, T3 stats)  M: Stats tab = fleet tok/s + the usage card per session, only
  from EvStats the bridge sent ("no stats yet" otherwise). D: the usage card in the right
  panel (M: also the context sheet). Under the composer one line: "76% context", plus at most
  two metrics at 80% or more (TestUsageLine); it opens the panel.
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
1. New session / compose button: no create-session call in the backend contract
   (slot: sidebar header next to the collapse icon; M: round button beside the tab bar).
2. Copy under the user message: no clipboard path in the client (slot: the M time row).
3. Model switch: contract is read-only (slot: the model label in the composer).
4. Per-child elapsed time in "Goals & jobs": goals/jobs carry no start time (slot: the row's
   right side, now status + i/max).
