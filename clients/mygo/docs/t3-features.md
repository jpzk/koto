# mygo-t3: feature map (current client -> T3 Code layout)

Base: jpzk/koto develop @ 031765d, clients/mygo. Breakpoint moves from 700 to 900 DIPs
(zoomed content width, as today). "D" = desktop (>= 900, 3 columns), "M" = mobile (< 900).
Concept map: thread = session; project = group; machine = the group's VM; Lineage = the
session's goals + jobs; Approval = open tool approvals (Session.Pending) or inbox items.

## 1. Session list / navigation

- Session list (cards, tree order -> working first then most recent, main/default leads)
  D: left sidebar (~300-360px) thread rows. M: list screen rows.
- Card content: group badge (initials, hashed color) + group name + relative age (now/7m/2h/3d)
  D/M: row line 1 "[badge] group  7m" (D) / leading badge (M). Kept.
- Card title (latest prompt, else bridge title, else session name)
  D/M: bold title line, ellipsis.
- Card sub line "group/session"
  D: sub line (T3 shows branch there; we show group/session, the honest equivalent).
  M: sub line with machine icon = "group VM" + session.
- Unread count badge (Session.Unread)
  D/M: small accent pill right of the age. Not in T3 design; kept (small, no conflict).
- Working state: turn clock (1m05s) + spinner in phase color
  D/M: status chip right "Working 1m05s" with spinner (T3 "Waiting 18s" chip).
- Settled state: check icon
  D/M: age text right (T3 shows age for settled, "Done" only for just-finished). We have no
  "done" signal distinct from idle -> settled rows show age; no fake "Done" chip.
- Pending tool approvals "!N" (Session.Pending)
  D/M: amber "Approval" chip (T3 Approval) with count in tooltip/label "Approval N".
- Permission mode chip (yolo/plan/confirm)
  D: kept as small pill on the sub line, right side next to the agent spot. M: same.
  T3 has no mode chip; kept because it is safety relevant (CONFLICT-light: extra element).
- Goals/jobs count "N·" on the card
  D/M: kept as the folded lineage hint "N" on the sub line; full list moves to the Lineage panel.
- Goal children under the card (fold chevron "N goals", goal rows w/ spinner, i/max, status;
  row opens goal-<name> session)
  D: stays nested under its card in the sidebar (indented rows), AND listed in right panel
  Lineage. M: nested under the card in the list. Goal sessions stay hidden as cards (as today).
- Search (sessions by title/ref; flat list while searching)
  D: sidebar "Search" row (magnifier) with icon buttons right. M: round search button top right
  toggles a search field under the title.
- Working / Settled counters
  D/M: bottom collapsible buckets "Working N >" / "Settled N >" (T3). Clicking a bucket folds
  that bucket's rows. M adds them above the tab bar as in ref.
- Group running/stopped (Group.Running)
  D/M: stopped groups' badge dims + "stopped" in sub line (was "(stopped)" in the old tree).
- ctrl+o next session (desktop shortcut)  -> unchanged, D and M.
- Mobile list <-> chat navigation (OpenChat / Back)
  M: list screen -> thread screen with round back button. Kept, plus bottom tab bar on list.
- Mobile drag-to-scroll + fling on list and chat (dragScroll) -> unchanged.

## 2. Thread (chat) view

- Breadcrumb "badge group / title"  D: top bar left (T3). M: thread header title + sub
  "group · session" (T3 "project · machine") with chevron.
- Messages: user = right bubble, assistant = markdown text, system = muted text
  D/M: as T3 (already close); M adds timestamp under user bubble (Msg.TS is real data).
  Copy button under the user bubble (T3) -> CONFLICT for now: clipboard write needs a
  syscall/js clipboard path that does not exist in the client; proposal: omit (no fake button).
- Markdown-lite (bold, inline code, fenced code box)  -> unchanged.
- Links: URLs (confirm modal then window.open), workspace paths (file viewer via /file)
  -> unchanged; D viewer stays a modal, M viewer full screen with back.
- Tool calls folded per turn "Worked for 20s · N tool calls >" with last-call preview, open
  shows each call + output  -> unchanged (matches T3 "Worked for 20s >").
- Streaming cursor on the running assistant message -> unchanged.
- Live line "spinner phase · clocks (detail) Stop" while a turn runs
  D/M: T3 "Waiting on N subagents ... Stop" line. Kept.
- Header status: phase text + turn clock, tok/s sparkline, fleet Σ tok/s
  D: top bar right before the panel toggles. M: compact phase in the thread sub line;
  sparkline moves to the right panel / not shown on M header (space).
- Images: thumbnails in user bubbles (click opens viewer)  -> unchanged.
- Auto-follow log end, keep position when scrolled up -> unchanged.
- Error text (errText)
  D: currently NOT shown on desktop (statusLine is dead code, regression). New: an error
  line above the composer on D and M (M already has it under the header).

## 3. Composer

- Draft textarea, Enter sends, Shift+Enter newline, IME-safe; steers while running
  D: big rounded box pinned bottom, placeholder "Ask anything" ("Steer the running turn"
  while running). M: pill composer. T3 placeholder mentions "@ files, $ skills, / commands":
  CONFLICT: we have no @/$// completion -> keep "Ask anything", do not advertise.
- Attach image (paperclip, file picker; phone: file or camera menu), drag-and-drop onto chat,
  attach chip with size + Remove, "image cannot steer" error
  D: paperclip bottom-left of the box (T3). M: "+" left of the pill opens file/camera.
- Model label (Group.Model)
  D/M: model pill right (T3 "Opus 5.5 High"). Display only: no model switching in the
  backend contract -> no dropdown chevron action (CONFLICT: T3 pill is a picker; we show it read-only).
- Send / Steer round button  -> right end (T3). Interrupt (stop icon) while running -> next to send.
- Mic button (M, T3)  -> CONFLICT: no speech input in the client/backend; omit.
- Usage strip under the composer (cpu/mem/space gauges, ctx chip, cache, 5h with reset clock, 7d)
  D: stays under the composer (commit c78cda2 moved it there on purpose and removed the old
  right panel). The new right panel starts HIDDEN for the same reason: chat keeps the width.
  M: kept under the composer pill (compact, wraps).

## 4. Right panel (desktop, toggleable) / mobile equivalents

- NEW context card (T3 machine/open/branch/commit/changes): only real data:
  group VM name + running/stopped, session, model, permission mode, pending approvals,
  ctx/tokens. Branch / commit / changes +0 -0 / "Open in editor" / "Setup worktree":
  CANNOT be backed (no git data in the contract) -> omitted, not stubbed.
- NEW "Lineage · N running": the session's goals (status, i/max, opens goal session) and
  jobs (id, status, cmd tooltip). T3 shows per-child elapsed time: we have no start time
  for goals/jobs -> show status + iteration instead.
- Toggles: 3 top-right icons in T3 (panel modes). We map: [terminal] [inbox] [right panel].
  M: thread header action pill (T3 terminal/branch/folder) -> [terminal] [inbox] [info sheet
  = right panel content as a full-screen sheet].

## 5. Global actions

- Operator inbox (approvals Allow/Deny, asks w/ options + typed answer + Decline, goal plan
  Approve/Re-plan/Dismiss, notes, Dismiss notes; count badge yellow/muted)
  D: inbox icon in top-right toggles + modal (as today). M: thread action pill and the list
  header; modal stays. T3 has no inbox; it is the koto Approval surface, kept.
- Shared terminal (tmux attach, resize/fit, keyboard incl. ctrl keys, Reattach, phone key row,
  split drag)  D: top-right terminal toggle, opens below the chat (split). M: action pill
  terminal button, chat above / terminal below. T3 ref has the same terminal icon.
- Sidebar hide/show  D: collapse icon next to the title (T3), show icon in the top bar.
- Logout + connection state (dot + "bridge connected"/"reconnecting")
  D: sidebar footer row: [connection dot + state] [log out icon]. No settings menu: the
  only setting would be zoom, see below. M: bottom tab bar "settings" tab -> settings screen (connection,
  log out). T3 "branches"/"stats" tabs: branches -> CONFLICT (no git data, omitted);
  stats -> fleet tok/s + usage of the selected session (real EvStats data).
- Zoom: ctrl/cmd + - 0, ctrl+wheel/pinch, persisted. NO on-screen control: it was removed on
  purpose (commit 342f875, TestZoomNoControl guards it), so the relayout does not bring it back.
- New thread / compose (T3 round compose button, desktop new-thread icon)
  CONFLICT: the backend contract has no "create session" call; sending to a new session name
  would need Send to an unknown session. Proposal: omit the button (do not fake it), or a
  follow-up adding a create-session verb to the bridge.
- Filter pills (M: All environments / All projects / Select), desktop filter + new-folder icons
  "All projects" -> group filter (real: groups list) kept as a filter. "All environments" ->
  CONFLICT: one environment (the koto host); omit. "Select" (multi-select bulk actions) ->
  CONFLICT: no bulk actions in the contract; omit. new-folder -> omit (no projects to create).
- Snoozed bucket (M ref) -> CONFLICT: no snooze concept; omit.
- Agent/provider icon per row (claude/codex/pi)
  The contract has no provider field. Group.Model is real: derive a glyph from the model
  name prefix (claude-* -> claude spark, gpt-*/codex -> openai, else generic dot). This is a
  derivation, not fake data; unknown models show the generic dot.
- Subagent card with avatars (T3)  -> maps to goals spawned by the session; shown as the
  Lineage panel, not inline in the chat (no per-message linkage in the data).

## 6. Login / PWA / platform (unchanged, outside the relayout)

- One-time code login screen (POST /auth), connecting screen  -> restyled to the theme only.
- PWA: manifest, service worker, icons, standalone  -> unchanged.
- e2e hooks (window.__kotoState / __kotoE2E, Snapshot incl. Layout()) -> kept; Layout names
  stay "desktop" / "mobile-tree" / "mobile-chat" / "mobile-viewer" for the e2e driver.

## CONFLICT summary (needs operator ok, all proposed as omit)
1. New thread / compose button: no create-session in the backend contract.
2. Branch / commit / changes / open-in-editor / worktree: no git data.
3. Copy under user message: no clipboard path yet.
4. Mic: no speech input.
5. "@ files, $ skills, / commands" placeholder: no completion.
6. Model pill is read-only (no model switching in the contract).
7. Snooze, environments filter, Select/bulk, new-folder, branches tab: no backing concept.
8. Lineage elapsed time per child: goals/jobs carry no start time.
