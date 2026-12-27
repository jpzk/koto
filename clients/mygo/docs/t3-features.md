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
One status text, same priority everywhere (desktop header, mobile thread header, row chip):
decision N > running phase + clock > "turn idle · goal running" > "VM stopped" >
"turn idle · <age>". The right panel's context card shows all three explicitly
(header dot "VM running"/"VM stopped", rows "turn", "goal"). The row chip uses the short
forms (Decision N / clock / goal running / age); a stopped VM shows "VM stopped" on line 1.

## 1. Session list / navigation

- Session list (cards; working first, then most recent; main/default leads)
  D: left sidebar (300px) cards. M: "Sessions" list screen (chats tab), same cards.
- Card line 1: group badge (initials, hashed color) + group name + status chip right.
- Group running/stopped (Group.Running; old tree "(stopped)")
  D/M: "VM stopped" in warning color after the group name on line 1 (TestStoppedGroupMarked); bucketed Settled (section 0).
- Card title (latest prompt, else bridge title, else session name)  D/M: line 2, ellipsis.
- Card sub line "group/session"  D/M: line 3 (T3 shows a branch there; the session ref is
  the honest koto equivalent).
- Unread count badge (Session.Unread)  D/M: accent pill on line 1 before the status chip.
- Working state: turn clock + spinner in phase color
  D/M: status chip right with the turn clock (phase color) + spinner on line 3.
- Settled state  D/M: age text right (now/7m/2h/3d) + check icon on line 3. No "Done" chip:
  no "just finished" signal distinct from idle.
- Pending tool approvals (Session.Pending, old "!N")
  D/M: amber "Decision N" chip (T3 Approval shape), tooltip "N tool call(s) wait for your
  decision" (TestDecisionChip).
- Permission mode chip (yolo/plan/confirm)  D/M: kept on line 3 (koto-only, safety relevant),
  styled as a small T3 pill.
- Agent icon per row (T3 claude/codex/pi glyph)  D/M: line 3, derived from Group.Model
  (agentKind: claude* -> spark, gpt*/o1/o3/codex -> openai hexagon, else dot). A derivation of
  real data, the contract has no provider field (TestAgentKind).
- Goals/jobs count "N·"  D/M: kept on line 3 (koto-only); full list in "Goals & jobs".
- Goal children under the card (fold "N goals", goal rows with spinner, i/max, status; a row
  opens the goal-<name> session)  D/M: nested under the card, unchanged. Goal sessions stay
  hidden as cards.
- Search (title/ref; flat list while searching)  D: sidebar "Search" field. M: round search
  button in the title row toggles the field; closing it clears the query.
- Group filter (NEW, T3 "All projects" pill)  D: "All groups" pill under the sidebar search.
  M: same pill under the title. Opens "Only <group>" options; one shared filter state so it is
  never hidden when the window crosses 900 (TestMobileGroupFilter, TestDesktopGroupFilter).
- Working / Settled counters  D/M: foldable bucket heads "Working N" / "Settled N"
  (TestBucketsFold).
- ctrl+o next session  -> unchanged (TestCtrlONextSession).
- Mobile list <-> thread navigation (OpenChat / Back)  M: card opens the thread screen, round
  back button returns. Layout names unchanged.
- Mobile drag-to-scroll + fling (dragScroll) -> unchanged (TestMobileTreeDrag).

## 2. Thread (chat) view

- Breadcrumb  D: top bar "[badge] group / title". M: thread header: title over
  "group · session[ · phase]".
- Messages: user = right bubble, assistant = markdown text, system = muted text
  D/M: as T3; M shows the time under user bubbles (Msg.TS).
- Markdown-lite (bold, inline code, fenced code box) -> unchanged.
- Links: URLs (confirm modal then window.open), workspace paths (file viewer via /file)
  -> unchanged; D viewer modal, M viewer full screen ("mobile-viewer").
- Tool calls folded per turn "Worked for 20s · N tool calls" -> unchanged (T3 shape already).
- Streaming cursor on the running assistant message -> unchanged.
- Live line "spinner phase · clocks (detail) Stop" while a turn runs -> unchanged.
- Header status of the SELECTED session (phase + turn clock while its turn runs, else "decision N" or "settled · age"; tok/s sparkline, fleet tok/s)  D: top bar right, before
  the action icons. M: phase in the thread sub line; tok/s on the Stats tab.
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
- Usage strip (cpu/mem/space, ctx, cache, 5h with reset, 7d)  D/M: under the composer
  (koto-only; c78cda2 put it there on purpose).

## 4. Right panel (desktop, toggleable) / mobile equivalent

- Context card (T3 machine card): group VM + running/stopped, session, model, mode, pending
  decisions, ctx/tokens. No branch/commit/changes/open-in-editor (no git data in koto).
- "Goals & jobs · N running" (T3 Lineage): the session's goals (status, i/max, opens the goal
  session) and jobs (id, status, cmd tooltip). No per-child elapsed time (pending operator).
- Panel starts hidden (chat keeps the width). D: top bar icons [inbox] [terminal] [context
  panel] (TestRightPanelToggle). M: thread action pill [terminal] [inbox] [Context] -> full
  screen sheet with the same content (TestMobileThread).

## 5. Global actions

- Operator inbox (approvals Allow/Deny, asks with options + typed answer + Decline, goal plan
  Approve/Re-plan/Dismiss, notes; count badge)  D: top bar inbox icon + modal. M: inbox button
  in the "Sessions" title row and in the thread action pill; modal unchanged.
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

- One-time code login (POST /auth), connecting screen -> theme only.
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
