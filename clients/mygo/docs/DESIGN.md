# mygo layout

The numbers live in `shell/layout.go`; this file says why. Colours are the
palette block in `shell/desk.go`. Flat: surfaces part by fill, no hairlines.

## Scale

- Spacing: 4 px grid. `sp1` 4, `sp2` 8, `sp3` 12, `sp4` 16, `sp6` 24.
- Type: `txtS` 12 (secondary, numbers), `txtM` 14 (body and titles on the desktop,
  secondary text on the phone), `txtL` 16 (header titles, body on the phone),
  `txtXL` 24 (screen titles). 12 is the smallest, everywhere (`TestNoTextUnder12`).
  Mono is for code, tool output, paths and the terminal only.
- Radii: `radS` 8 (rows, buttons), `radM` 12 (cards), `radL` 16 (bubbles,
  composer); round things use half their height.
- Font: the client asks for the theme's default family, which MyGo's canvas text
  engine maps to `system-ui, -apple-system, "Segoe UI", Roboto, ...`: SF on Apple,
  Roboto on Android, Segoe UI on Windows. Nothing to change there. The headless
  container has none of these and falls back to DejaVu Sans, which is about 15 %
  wider and has taller lines, so the screenshots are a worst case for width, not
  what a phone shows.

## Edges (sidebar and phone list)

    |<- 8 ->|box                                      box|<- 8 ->|
            |<- 12 ->|content            content|<- 12 ->|

Search, group heads, session, goal and job rows and the footer all use the same
box (`listInset` 8 from the edge) and the same padding inside it (`rowPad` 12).
Statuses and modes end 20 px from the right. A level keeps the box and the right
edge and indents only its content, by `step`: 16 px on the desktop, 12 on the
phone. Below `maxDepth` rows no longer move in, so the deepest title keeps 55 %
of a phone's width (`TestDeepestTitleRoom`). The phone has no group rows, so its
sessions start at the edge.

## The tree

    group             name, count, one status, chevron, "+"
      session         two lines
        goal          one line, opens the goal's session
          judge       the session its judge reviews in
          goal        one set from that goal's session

- Background jobs are hidden for now, everywhere: rows, counts, tooltips and the
  statuses that only a job gives. `showJobs` (`tree.go`) is the one switch; on,
  running jobs are rows under what started them and the finished ones a count.
  The warnings before a VM restart and before a delete still name them.
- A job or goal is under what started it (`buildTree`). Where that is not in the
  list any more, the group takes it: nothing vanishes and no origin is guessed.
- Every row that holds others comes folded, so a fresh browser lists the groups.
  Its chevron opens it; all but the chevron opens the session. The opened rows are
  kept in the Store (`koto.opened`, 256 rows at most, what cannot be read opens
  nothing, rows that are gone drop out at the next tap). Only a tap on a chevron
  changes a fold, no update does.
- A folded row shows the most urgent status of what it hides, if that is more
  urgent than its own: decision > error > running > unread. Decisions and unread
  messages add up.
- "VM stopped" shows on the group only.
- Order: what has a decision or runs first, then by latest message; main and the
  default session lead among equals. A session just created counts as recent.
- Rows never move away from under a click: while the pointer is over the list, or
  a finger presses, drags or has just flung it, the order stands and new rows come
  last. It catches up once the list is let go (`ordered`, `holdList`).
- A search shows a flat list of the sessions that match, each naming its group. It
  is over all groups, on the phone too.

## One group at a time (phone)

`groupmenu.go`. The desktop has the tree of all groups and none of this.

- The title is the group's name, the list its sessions and goals. "+" beside it
  makes a session in this group. A stopped VM is said in a line above the list, as
  there is no group row to say it.
- A tap on the title opens the menu: each group with its sessions counted and the most
  urgent status in it, a question in the inbox included. Back, Escape and a tap beside
  the menu close it.
- Order (`menuGroups`): the pinned groups in the order in which they were pinned, then
  the others by what happened last (a message, a new session, something for the inbox),
  then those with a stopped VM. A pinned group stays on top when its VM stops. While a
  finger is on the menu or a pin line is open, no row moves.
- An amber dot by the title says that another group waits for a decision. Unread
  messages make no dot.
- The group last open on this device shows first (`koto.group` in the Store). If it is
  gone, the first of the menu does, and stays.
- Opening a session of another group, from the search, the inbox, a link or the
  history, makes that group the shown one, so back leads to its list.

## Pins

- Groups and sessions are pinned in the daemon (`pins.go`, rpc `Pin`), so every device
  has the same. They keep the order in which they were pinned; activity moves none.
- Desktop: a "Pinned" section above the groups, only there when something is pinned.
  Its rows name the group and stay when the group is folded. They show no children, so
  their status counts what is under the session. The session keeps its place in the
  tree, which has no mark of it.
- Phone: pinned sessions come first in their group, pinned groups first in the menu,
  both with a small pin on the second line.
- Pin and unpin: the session's menu in the desktop's header, its sheet on the phone. On
  the phone holding a row for 0.45 s opens a line under it with "Pin" or "Unpin"; a group
  has a "more" button for the same. A hold is no tap: letting go opens nothing.
- An older daemon does not say that it keeps pins (`can_pin`). Then nothing offers one.
- A goal's sessions cannot be pinned.

## Session row (52 px desktop, 68 px phone)

    title, medium weight, ellipsis ......... [one status]
    session · model · effort .............. [v] [Y]

- Line 1: the title and one status, by priority (`rowStatus`, `TestRowStatusPriority`):
  1. decision: "Decision N", solid amber, the only solid pill in the list
  2. trouble: "retrying" while the provider retries (coral text); in a search
     result also "VM stopped"
  3. running: spinner and turn clock, or a green dot and "goal" when only a goal
     of the session runs
  4. unread: lavender dot and count
  5. age: "3m", "2h", "new" (muted)
  What a higher status hides is in the row's tooltip; an unread row keeps a bold
  title whatever its status.
- Line 2: muted. The session name shows only when it is not already the title.
  Every session row ends in its permission mode, one letter in a square as high as
  the line (`modeBadge`): Y yolo coral, C confirm amber, P plan blue, ? a mode this
  client does not know, on a 12 % tint of the colour (at least 4.5:1 on every row,
  `TestModeLetterContrast`). Same width in every row, so the letters line up. It is
  no status: other shape, other place. The tooltip says the word and what it means;
  the panel has the word. Goal and job rows have none.
- The chevron sits on line 2 so that line 1 has one thing on the right.

## Goal and job rows

A goal is 28 px on the desktop and 44 on the phone, where it is tapped. A job is
no target: 28 and 32 px.

## Create and delete a session

- "+" ends a group's row, its glyph on the list's edge, beside the fold target. On the
  phone it is in the header, for the group that shows.
  The form has the name, the mode the session starts in, and the error inline.
  The session is selected, and so can be written to, once the daemon has it: a
  message that got there first would start it in yolo.
- Delete is in the header's menu and the panel (the sheet on the phone), away
  from the chevrons. The dialog names group/session and says what goes; Cancel
  has the focus. Not offered for the default session, a goal's sessions and main.
- Live work (a decision, a turn, a goal, a job) blocks the delete and is named.
  The bridge asks the daemon again, and also about the queue.
- The row goes when the daemon has confirmed. For 5 s a list from before that
  cannot bring it back, then the daemon's list counts again (`changes`).

## Clear a session

- "Clear session" stands above "Delete session" in the header's menu, the panel and the
  phone's sheet. Also for default sessions and main, not for a goal's sessions.
- The dialog is the same on both: it names group/session, says what is lost and, muted,
  what stays. Cancel has the focus, "Clear session" is in the danger colour. It says when
  a stopped VM has to start first and that background jobs go on.
- A turn, a decision or a goal blocks it and is named, as for a delete.
- Nothing changes until the daemon has confirmed: "Clearing", and an error stays in the
  dialog. Closing it does not stop a clear; an error then shows above the message box.
- Then the chat is empty and the phone goes back to it. The row stays where it was, with
  its name and mode. The draft stays. Other open clients empty the chat too.
- A daemon from before `keep_listed` takes a named session off its list, and koto-web puts
  it back. If that fails the dialog says that the session was cleared and is off the list.

## Change a session's mode

- A chip in the message box always shows the mode, in the colour its letter has on the
  rows, on the left beside the attach button. It opens a picker with
  a line per mode: a popover above the chip, a sheet from below on the phone. The mode
  row of the panel opens the same one.
- It is for this session only. Yolo asks "Run tools without asking?", No has the focus.
- While a turn runs or a decision is open, any change first says that the running work is
  stopped and begun again and that open approvals are denied. The daemon does both.
- The chip and the rows keep the old mode until the daemon has confirmed, which may take
  10 s and more. Meanwhile the chip has a spinner and a line in the box says what it
  waits for. An error shows where errors do, and the old mode stays. For 5 s after the
  answer a list from before cannot bring the old mode back (`modeCall`).
- Only the modes of the group's provider are offered (`modes` of a group). A goal's
  sessions show theirs and cannot be changed: the goal loop owns them. The same with an
  older koto web, which sends no `modes`.
- The phone's box has the model too only from 390 px on and while no turn runs; the
  draft keeps 70 px at least (`TestModeComposerRoom`).

## Configure a group

- "Configure <group>" is in the header's menu, the panel and the phone's sheet. The form
  has the fields of the TUI's ctrl+e dialog in its order, label left, control right; the
  fields scroll, the title and the buttons do not.
- Changed fields have a bold label and only they are sent. A field the daemon did not
  report is locked. Another provider takes its default model along.
- What opens the VM up (network, root, KVM, ports, an emptied allow list) says so under
  the field, amber once it is a change.
- "Save" becomes "Save and restart" when a change needs the VM to start again; the line
  above it names the turns and jobs that cuts off. A stopped VM is left stopped.
- If the values were saved and the restart failed, the button offers just the restart.

## Headers

Title, then one short muted status. The group shows in the desktop header only
when the sidebar is hidden (the selected row has it otherwise). tok/s moved to
the Usage card. The inbox count overlaps its icon.

## Stats (phone tab)

Groups only, never a session: a group with ten sessions has one card. What is
about a session (context, cache, tokens) stays in its Usage card.

- On top one card for all groups: the output in large, the account's limits once,
  from the newest reading of any group, the host's disk, the memory promised to
  VMs and how many groups run.
- Under it the menu, "Show: All groups". Open, it lists every group with its
  speed, 44 px a row, in the place of the cards. Back closes it.
- All groups: a short card each, by name, with output, cpu, memory, disk and the
  root filesystem ("rootfs"), which fills up with installed packages.
- One group: a single card in full. The sizes stand under the bars ("1.7 of 4 GB"),
  then what it costs the host, its setup, and its work over all its sessions.
- A picked group that goes away leads back to all groups.
- What is not known has no row; it is never a 0. What is old says "old", and a part
  of the top card that is older than the speed says so itself.
- The desktop has no Stats place. Its right panel has the Usage card of the open
  session, with the VM and the root filesystem of its group.

## Inbox

- Decisions first, the one that waits longest on top, then the notes. A card has
  its group and session, how long it waits and its deadline, the whole question
  and every option: long ones wrap, nothing is cut. A tool call opens its full
  input on request.
- A tool call spells out what does not show (`\u202e`), and marks line breaks in
  its summary (`↵`). A plan card says how the goal would run and leads to its
  session: the plan is there, the card has the goal only. A note says whether
  the agent or koto sent it.
- An answer is sent once. The card locks and says "Sending", then what was
  decided; a failure says why, unlocks and keeps the typed text. If the TUI or
  another browser was first, it says what was decided there. Nothing is resent
  after a reconnect.
- A card that is new or has just moved ignores taps for 0.6 s, so a list that
  changes never puts another card's button under the finger. Notices go below
  the list for the same reason.
- Three filters combine: type (All, Decisions, Notices), severity (All, High,
  Normal) and group. Only notices have a severity, so choosing one shows notices
  only, and it is off while Decisions is chosen. Groups with an open decision
  come first (amber dot), then by name; their chips scroll sideways inside their
  row. Each choice has the count a tap on it would show, the other filters
  applied. No filters while there is nothing to choose.
- On the phone the type is one row and severity and group open behind a button,
  which has how many of the two are on: three rows would push the list off a
  small screen.
- A filter hides cards, never that something waits: a line counts the hidden
  decisions, whichever filter hides them, and the badge on the inbox button
  always counts everything. An empty list says which filters are on and resets
  them. Opening the inbox starts at All; coming back from a session opened out of
  it keeps the filters.
- Clearing takes the notes all filters show and says how many ("Clear 3 in home"),
  never a decision.
- The phone has compact rows instead of cards (`inbox_swipe.go`): whose it is and
  when, one or two lines of text, one button. A tap opens the row to the whole
  card, its chevron folds it. The desktop has cards only.
- A swipe moves the row with the finger and says what it will do; past 35 % of the
  width (140 px at most) letting go does it, below that the row springs back. A note
  goes left to be dismissed and right to open its session.
- **A swipe never answers a decision.** Either way it only opens the card, and its
  buttons then ignore taps for 0.6 s, as those of a card that moved do. A drag that
  starts on a button of an open card is no tap on it. `TestSwipeNeverAnswers`.
- A touch is a scroll or a swipe, decided once, after 8 px. A swipe does not start
  within 24 px of the screen's edges, where the browser's back swipe does. While a
  finger is on a row, items that come and go wait until it lifts.
- Everything a swipe does has a control too: the button on the row (Dismiss, Show
  the answers), the session's name, and Dismiss and Open session on the open card.
- A note dismissed on the phone can be undone for 5 s, below the list; a second one
  starts the time again and Undo brings both back. koto hears of it only then, as it
  cannot bring a note back:
  - Leaving the inbox changes nothing: it is sent when the time is over.
  - A page that closes first has sent nothing: the note is back at the next visit.
    A page in the background sends when it is shown again.
  - Without a connection sending fails and the row comes back with the error.
    Nothing is resent by itself.
  - "Clear" leaves out notes that wait for their undo, so none is sent twice.

## Info card

Group and VM state, then session, turn, model and mode. Values do not
repeat their label.

## Chat

Column 760 px at most, 24 px side padding (16 phone), 16 px between messages,
line height 1.5, bubbles at most 80 % of the column.

### Long conversations

A session has thousands of messages, the screen a few. Whatever draws a frame
(a key, a scroll step, streamed text, the spinner of a running turn, new stats)
draws the whole window, so a frame must not cost more in a long chat
(`chatlog.go`, `chatlog_test.go`, `BenchmarkLongChat`).

- The log is a `ui.List`: only the rows near the screen are built. A row is a
  message or a run of tool calls. A height is an estimate until its row was
  shown once, so the scroll thumb moves a little on a far jump. The text that is
  read does not.
- A message keeps what its text parsed to. It is parsed again when the text or
  its cursor changes, and the parse goes away with the message.
- At its end the log follows new text. Scrolled up it holds the row that is
  read. A fold keeps its line where the finger is, at the end of the log too.
- Scrolled up by more than a line or two, a round button with an arrow hangs over the
  lower right corner of the log, above the message box (`toend.go`). It takes no room,
  so nothing moves when it comes or goes. A tap goes to the end, the log follows
  again and the keyboard stays. An accent dot says that something came in below
  since the log last followed its end, also more text of the same reply.
- Images in rows that are not built keep their slots and load when they are less
  than a screen away. A video that is scrolled away stops, and stays open.
- A reply that streams costs what is new, not all of it again (`smooth_test.go`).
  The parser goes on at the block that is still open (`blockParser`). A block of
  code, and a paragraph that got long, are laid out in pieces one under the other
  (`pieces.go`), so only the last piece changes. A paragraph is cut where a line
  ends anyway. It is not cut in text from right to left or at a picture.
- Pieces are one text to select and copy, with the newlines they were cut at.
- On the phone a long message builds only its parts near the screen (`near.go`).
  The others leave room as high as they were. On desktop all parts are there,
  because a selection can reach over what is not on the screen.
- A fling moves before the rows are built (`dragScroll.ahead`). The library runs
  the view again for a new place, and the first run then builds no rows.
- `?mock=1&long=5000` adds the session main/long with that many entries.

## Queued prompts

What waits for the running turn stands between the chat and the message box
(`queue.go`, `queue_test.go`): "Queued · N", then the prompts in the order they
run, three rows high at most, then it scrolls.

- A row is the text, two lines at most, and a small line: goes next, image, who
  queued it, when. A tap shows all of it. The text can be somebody else's, so it
  is plain: no markdown, no links.
- "Send now" cuts the running turn and sends that prompt, by its id. Not on an
  image, a steer (it goes next anyway) or in a goal session.
- A prompt that starts leaves the list and stands at the end of the chat, marked
  "starting", until its message comes. It is in one place at any time.
- While a turn runs the round button is Steer; with an image it is Queue.
- A message that was refused goes back into the message box, or waits until the
  box is empty when something new was typed there.
- The tree has "N queued" on the second line of a session, and on a folded row
  the sum of what it hides.

## Touch

Everything tappable on the phone is at least 44 px tall, without spacer rows.

## Images

An agent message shows a workspace image for `![alt](path)`, or for an image
path alone on its line. It fits the column and is at most 320 high (240 on the
phone), never scaled up; the alt text or file name is under it in 12 px. A tap
opens the viewer. Web addresses are never fetched, they stay links.

- Its size is unknown until it is there, so its place starts at the largest
  height. A smaller picture, or the one failure line, keeps that room while it
  is on the screen: a loading image never moves the text being read. It takes
  its real height once it is off the screen, when a new entry or the turn's end
  moves the log anyway, in the first 2 seconds after the log opens, or after a
  tap on Retry (`settleImages`).
- A failure is one line: the reason, the path as a link, Retry.
- The chat asks for a preview (`backend.PreviewReader`). The guest makes it from a
  jpeg or png over 100 KB: at most 1520 x 640, twice the largest room in the chat,
  jpeg, or png where something is transparent. So it is sharp, and takes the same
  room as the original. A small file, a gif, a webp and a guest without previews
  give the file itself.
- A tap opens the original. Until it is there the viewer shows the preview, under
  the line "Loading the original", and zooms it already; the view stays when the
  original takes its place. If it does not come, the preview stays and the line says
  why. Nothing is kept in the browser.
- Only images on the screen or less than a screen away load, 3 at once, 12 per
  message; decoded pictures keep at most 64 MB.
- A picture the user sent is a 160 x 120 thumbnail in the message. Only the client
  that sent it has its bytes; after a reload and in another client it loads from the
  group's `.cs/uploads`, by the same rules as above (`sentimage.go`). The room is the
  same in both cases, so nothing moves. The viewer calls it "image" and never shows
  the internal path. When the file is gone the message has one line: "No picture,
  file gone", with Retry.

### Zoom in the viewer

A picture opens at fit and has its own zoom (`viewzoom.go`), never stored.

- Two fingers zoom around the point between them and carry it along; one finger
  moves the picture, up to its edges. A finger that lifts or lands moves nothing.
- Double tap: 2.5 times fit at the tapped point, and back to fit.
- From fit to 5 times fit, or to the picture's own pixels where that is more.
- Buttons in the header, 44 px on the phone, do it without a pinch: out, fit, in.
  The header keeps its size and Back stays in place.
- On the desktop a touchpad pinch, ctrl with the wheel, a double click and a drag
  do the same, and the arrow keys move a zoomed picture.
- The app's zoom and its stored value stay while a picture is open. A text file
  has no zoom of its own, so there a pinch is still the app's.
- The point in the middle of the view is kept, so turning the phone shows the
  same place.
- It draws from the textures; the file is not decoded again for a zoom. Every
  frame draws all sizes in the middle of the view, or MyGo drops the unused ones.

## Videos

`![alt](path)` with a path that ends in .mp4, .m4v or .webm, or such a path
alone on its line, shows a tile with a play button and the file name under it.
Web addresses are never fetched, they stay links.

- Nothing at all is asked for before the tap, not even the length. The tap opens
  the bridge's `GET /video` and plays it in the tile, never full screen.
- One video is open at a time: opening another closes the first.
- The tile is 16:9 with the controls below the picture, inside it. It keeps this
  size while it loads, plays or fails, so the text never moves.
- The picture is a browser's video element over the canvas (`video_js.go`). It
  takes no input. Each frame places it where the canvas paints the tile, cut to
  the log. It hides and stops when it is scrolled away or under a dialog, a menu
  or the viewer (a context menu is the page's, over it), and is
  removed when its message, session or screen goes.
- The picture follows the seek bar while it is dragged (`shell/scrub.go`). Every
  seek is a read in the guest: one is under way at a time, at most five a second
  start, and each goes to where the bar is by then, so nothing queues up. Letting
  go seeks to the exact end.
- A playing video pauses for the drag and plays on after it. Until the last seek
  is done the bar stays where the user put it, whatever the player reports. A
  drag ends when its video closes, scrolls away or is covered.
- On the phone the bar is 44 px high and a drag on it does not scroll the chat.
  The left and right arrow keys move it by 5 seconds.
- The address needs a ticket, which ends after minutes or with koto-web. When the
  element is refused, `player` gets a new one and goes on at the same position,
  playing or paused; the tile shows no jump. It waits some seconds for a
  koto-web that restarts.
- A failure is one line in the tile: the reason and Retry.
- `ui/video` of the library is not used: it starts a frame after the tap, where
  an iPhone has no sound, and draws the whole chat for every video frame.

## Attach a picture

A jpeg, png or webp over 300 KB is made smaller before it is sent
(`backend.Image.Smaller`, `shell/attach.go`).

- A photo is at most 2048 on its longer side, a screenshot 2576. The shorter side
  stays at least 1080, so a long page keeps text that can be read. The models look
  at 1568 to 2576 pixels at most.
- The chip shows the picture, its name, the size **that will be sent**, "was" and
  the size before, and "personal data removed" if there was any.
- "Original" sends this one picture in full, "Smaller" goes back. The choice is not
  kept for the next picture. The original has no metadata either.
- While it works the chip says "Making it smaller", with a spinner, and Send waits.
  Remove ends the work. The page goes on: the work gives way every few
  milliseconds, as a browser page has one thread.
- It is upright and has no metadata. Transparency stays (png). A gif, an animated
  png or webp, a small file and one that would not get clearly smaller go as they
  are.
- When it fails the chip says "not made smaller, the original goes".

## Attach a video

The paperclip and a file dropped on the page take pictures and videos (mp4, mov,
webm, up to 100 MiB). `shell/attachvideo.go` has all of it that is not the
platform's.

- The file is checked and cleaned before it can go (`backend.NewVideo`). A
  message over the box says "Checking", with Cancel. Location, camera data and
  tracks that are neither picture nor sound go; a file whose structure is not
  known completely is refused, with the reason.
- Then it is a chip: a still from the cleaned file, name, length, size, a line
  "personal data removed" if there was any, and Remove. Without a
  still (a codec this browser does not play) there is a play sign.
- It goes with Send, with text or alone. A video cannot steer: during a turn the
  button says Queue, as for a picture.
- While it uploads a row has the name, how much has gone, a bar and Cancel. The
  message box is free: text goes past it. One video uploads at a time, a second
  one waits in its chip.
- Koto queues the message once it has the last byte. Cancel or a failure sends
  nothing and puts text, video and place back. Only when the connection ends
  after the last byte is it not known, and the message then says to look.
- In the user's message the daemon's line `[video: .cs/uploads/vid-..]` is a
  tile as under "Videos", also after a reload. Only this exact form, only in a
  user's message: the directory is hidden for all other paths. In a text of an
  agent it stays text. Until its turn starts the file is not in the guest, and
  koto keeps only the newest uploads; the tile then says "file gone".
- What a platform has to bring is behind two small interfaces: `shell.VideoKit`
  (the file dialog, the still) and `ws.Uploader` (the request with its
  progress). The browser has both. An app without them attaches pictures only.

## Back

The browser's back button, Android's back, the iPhone's swipe, the Back buttons
in the app and Escape are one step in one history (`shell/nav.go`). After every
frame the history follows the screen, so what opens or closes something does not
have to know of it.

- An entry is a place: the list or a session, then one for each thing open over
  it (file, inbox, terminal, panel, sheet, tab, menu, dialog). Back closes the
  last one first. File, session, list, out of koto.
- Phone: back from a session is the list, however many were opened one from the
  other. Out of the inbox it is the inbox. Desktop: each session is a step.
- ctrl+o again within 2 seconds is the same step: back returns to where the walk
  began.
- Only what the user does makes an entry. The same session again, updates, a
  reconnect, a resize and a reload make none.
- No dead steps: a deleted session, a destroyed group and a closed dialog are
  passed over. From the first screen the browser's back leaves koto; Escape and
  the app's Back stay there.
- Back on a dialog is its Cancel. Forward does not open a dialog or a menu again.
  Drafts and typed answers stay.
- In a terminal Escape is the guest's; back closes the terminal.

The address is `#/g/<group>`, `#/g/<group>/s/<session>`, `#/inbox` or nothing: no
text, no file path. A reload, a bookmark or a link shows that place, after the
login too; what was open over it is gone. The fragment is hostile input:
`parseAddress` bounds it, a name counts only if the daemon lists it, and an
address only ever shows something. Anything else is the list with a quiet line.
A pairing link's code (`#pair=`) is taken off with replaceState before the app
writes its first entry (`TestPairingCodeNeverInHistory`).

## Start of the web page

The page shows a bar with the bytes only for a real download: the first visit, or a
new version. When the app is in the cache of the service worker or of the browser,
the bar is full at once and says "starting…", and the browser gets the response as it
came, so it can use the code it compiled before. A response wrapped for counting is
compiled again each time (#289). `e2e/loadbar` checks both.

## Pairing

Until koto has answered whether the browser is logged in there is no login screen:
`shell/connect.go` says "Can't reach koto, retrying" and asks again, after 1 to 10
seconds, or at once when the browser is online again or the page is shown. Only a
401 is a no. A pairing link waits for that.

The login screen opens on the scanner: the camera's picture and the way to the
fields, address and pairing code. Where there is no camera the fields show with
the reason (`shell/login.go`, `camera_js.go`).

- A code of this page's origin logs in at once. One of another koto shows its
  host and asks, then the browser goes there with the code in the fragment, as
  from that koto's own link. There is never a request to another origin.
- A QR code is hostile input, a typed address nearly so. `ParsePairLink` takes
  `https://host[:port]/#pair=<6 hex>` and nothing else: no name or password, path,
  query or http, but for this device. Hosts show in punycode. Table tests:
  `TestParsePairLink`, `TestParseTypedAddress`.
- A refused code is never sent twice by the scanner: 5 wrong tries kill the code
  the bridge has. One that could not be checked rests 3 seconds.
- The camera is off after the login, on the fields, on leaving and while the page
  is hidden. A picture goes into Go's memory, where the next one overwrites it;
  none is kept or sent.
- `qrscan` decodes the middle square, at most 480 px, and rests three times as
  long as that took, at least 200 ms: the page has one thread. Its tests read
  codes made by `bridge/qr.go` (`qrscan/qrtest/codes.txt`).

## Native login

A native build has no koto-web that served it and no browser that guards the
login (`link_native.go`, `backend/ws/native.go`).

- First start: address and pairing code. A pairing link pasted into either field
  is taken apart, so the host shows before the login.
- https only, with the system's certificates. There is no "connect anyway". http
  is for this device, checked at the connection and not only in the name.
- The cookie and the secret go to the paired origin and along no redirect, not
  even one to the same host.
- Both halves and the address are one record in the platform's protected store.
  Without one they stay in memory and the login screen says so before the login.
  A store that is locked is not written over.
- "Can't reach koto, retrying" has "Use another address" there: an app has no
  address bar. Going back keeps the last login.
- A logout forgets both halves and keeps the address.
- What an app cannot do yet is not offered (camera, location), or says so where
  the content is there anyway (videos).
- The mock runs with `-mock` and never as a fallback.

## Links

A web address, a workspace path and `[text](either)` are links in every text
from people and agents: messages, headings, lists, tables, notices, inbox
cards and files in the viewer. Code blocks, tool output and commands to
approve have whole `http://` and `https://` addresses only, never a path by
guess. Text inside a button (a fold's summary, a row of the inbox list) has
none.

- Accent colour, underlined, a hand cursor and the address as a tooltip on the
  desktop. Right click or long press copies the address. Long ones wrap.
- A link is as high as its line, not 44 px: more would cover the lines above
  and below it. On the phone a finger that lands beside it takes the nearest
  link within 14 px (`touchReach` in the library), so neighbours never overlap.
- A click or tap opens a new tab inside the browser's own click event
  (`linkTap`, `open_js.go`); Safari blocks it a frame later. A drag, a scroll
  and a press that stops a fling open nothing.
- Only http and https open, anything else stays text. A dialog with the real
  address comes first when the text shows another host than the target, or the
  address is http, has a name or password, letters that can look like others,
  or hidden characters (`linkReasons`).
- Nothing is fetched for a link.

## Privacy

Private by default: photos and videos never carry location. It is possible to share a
location, but only explicitly, with Location in the attach menu, visible before
it goes. It is never read from a photo or a video and never added to one.
`backend.NewImage` removes it with all other metadata (README, "Images are sent
without metadata"), `backend.NewVideo` from a video. `TestPrivateByDefault`,
`TestPhotoNeverBringsPlace` and `TestVideoNoPlace` hold
the rule.

### Telemetry

The client tells the operator's own koto how it runs: names from a fixed list and
numbers, never a text (`telemetry/`, docs/client-telemetry.md in the root). To
measure something new, add its name to `protocol/koto.proto`, the collector and
that doc. Never pass an error's text or a name along. Measuring a frame must
allocate nothing (`TestTelemetryFrameAllocatesNothing`). It has no part of the
screen: there is nothing to see.

## Location

"+" (the paperclip on the desktop), then Location. The browser is asked for the
position by that tap only, once, fresh (`TestPlaceOnlyAfterTap`); nothing watches
it and nothing keeps it.

- A chip in the composer shows the place as it will be sent, with Exact (chosen)
  or Approximate, and Remove. It goes with Send, alone or with text and an image;
  a steer carries it too. It belongs to the session it was asked in: it does not
  follow into another one, and an answer that comes after its chip is gone is
  dropped.
- It is one line of plain text at the end of the message:

      [location: 52.52000, 13.40500 ±12 m, 2026-12-28T11:30Z]
      [location: 52.52, 13.40 ±1 km, 2026-12-28T11:30Z]

  Latitude, longitude in WGS84 degrees, a dot in every locale; how far off it may
  be, rounded up; when it was read, in UTC. Exact has five decimals and metres.
  Approximate has two decimals and whole kilometres, which cover the rounding (up
  to 790 m) and the device's own accuracy. No altitude, speed or heading.
- Without a position the chip says why: denied (and where to allow it), not
  known, no answer in 15 seconds (a minute if the browser's question is never
  answered), or a page that is not secure. Try again asks once more.
- A position older than a minute says its age and offers to read it again.
- In a user's message the line shows as a block. A tap asks first, then opens
  openstreetmap.org in a new tab: that tells the map's makers the place. No map
  loads in the app. The same line from an agent stays text.

## Voice messages

Hold the send button for 250 ms to record, let go to send. There is no button of
its own. `shell/voice.go` has the rules and `shell/voiceview.go` draws them, both
for every platform; what a platform adds is one `shell.Microphone`
(`voice_js.go` in the browser, none in native builds yet). `voice/` steps the
sound down to 16 kHz, cuts it into pieces, levels them and refuses silence;
`voice/line.go` has the pieces turned into text in order, with retries.

- **A tap** does what it did. With nothing to send it says "Hold to talk".
- **Held:** a bubble over the message box, on the side of the button, with a red
  dot, the time against the limit ("0:12 / 2:00") and live bars of the real level.
  The last 10 seconds count down.
- **At 2 minutes** it stops and is not sent: the dot turns grey, "That is the limit.
  It is not sent yet.", Send and Cancel. The finger that is still down does nothing.
- **The pieces are invisible.** One recording is one bubble with one time, one state
  and one error, and becomes one message. No count, no text of a piece.
- **Slide** 80 left cancels, 64 up locks: it goes on without the finger, with Send
  and Cancel. Escape cancels too.
- **Only a release that is seen sends.** A finger the system takes away, a second
  finger, a hidden page, another session or a lost microphone cancel.
- **Permission:** the browser's question ends the hold, because the finger is
  needed for the answer. Then "Hold to talk" again.
- **Let go:** the bubble moves into the chat at the user's side, with the bars of
  what was said and "Turning into text", with Cancel until it is sent. The text
  steers or queues as a typed one does. Its message keeps the bars until the page
  is loaded again. Spoken messages go out one at a time, in order.
- **Nothing is sent** when it is too short (0.3 s), silent or failed. The bubble
  or a hint says why, with Retry and Cancel where that may help, else Dismiss. Both
  are for the whole message; Retry does only what has no text yet.
- **The message box is not touched:** a draft stays and the keyboard neither opens
  nor closes.
- **Without holding:** slide up to lock. With nothing typed, Enter on the focused
  button or a screen reader's click on it records in the locked state. The attach
  menu has no entry for voice.
- **Without an engine** in koto-web, or without a microphone in the platform, all
  of this is absent.
- **Private:** the microphone is on from the hold to the release, or to the limit.
  The sound goes to the operator's own koto-web, in memory, the first pieces while
  the user still talks, and there is no playback. No speech
  recognition of the device or browser is used, not even as a fallback.

## Keyboard

The message box's buttons (send, steer, interrupt, attach, remove) leave the
focus in the draft while the keyboard is open, so it stays open
(`keepKeyboard`). A closed keyboard stays closed.
