# Client telemetry

The koto web client (browser and app) measures how it runs and sends the
numbers, with errors, warnings and crashes, to your own koto. The daemon exports
them through the OpenTelemetry setup it already has. This doc lists every metric,
log, label and limit. Source: `clients/mygo/telemetry` (collector),
`clients/mygo/bridge/telemetry.go` (koto-web), `protocol/clientcheck` (what a
batch may be), `daemon/client_telemetry.go` (export).

## Where it goes

    client -> POST /telemetry on koto-web -> rpc ClientTelemetry -> OTLP

- Only to the koto the client is logged in to. Nothing goes to the makers of koto
  or to anybody else, and nothing leaves the host unless you set an OTLP endpoint
  (`OTEL_EXPORTER_OTLP_ENDPOINT`).
- koto-web also writes every error, warning and crash to its own log, which is
  part of the daemon log (subsystem `web`), with or without OTLP.

## Switching it off

- `KOTO_CLIENT_TELEMETRY=0` in `/etc/koto/koto.env`, then restart the daemon.
- Without an OTLP endpoint it is off by itself.

Off means: the daemon records nothing, the client is told so with its first
batch, stops counting and sends errors only, which koto-web logs. A daemon
without the RPC, or a role without the verb `client_telemetry`, counts as off. A
koto-web without `/telemetry` is asked once and then left alone.

## What is never in it

No prompt, answer, file name, group or session name, address, login data or
location. There is no field for free text: every name is an enum of
`protocol/koto.proto`, all else are numbers. The two strings are

- the version: three numbers, or `dev`;
- the stack of a crash: function, base name of the Go source file, line. A
  function outside the client, its toolkit and the standard library is `other`.
  Arguments, addresses and the message of the panic are left out, because they
  can quote data.

An error is its kind, not its text. The size of a chat is a range. Client,
koto-web and daemon each hold a batch to these rules, and the daemon's redaction
(`daemon/otel_redact.go`) runs over the logs as well.

## Metrics

Labels on all but the last three: `client` (`browser`, `app`) and `layout`
(`phone`, `desktop`). Further ones are named below.

- `koto.client.frame.duration`, histogram, ms: the work of the view code for one
  frame: building, layout and recording what to paint. It is **not** the time
  until the picture is on the screen; the graphics chip's part is not in it.
  Borders 1, 2, 4, 8, 16, 33, 50, 100, 250. Labels `doing` and `chat`.
- `koto.client.frame.worst`, histogram, ms: the slowest frame of each batch, per
  `doing` and `chat`. Same borders and labels.
- `koto.client.frame.slow`, counter, {frame}: frames over 16 ms. Same labels.
- `koto.client.start.duration`, histogram, ms: start of the client until the
  first session shows. Not measured if the user had to log in or left that session
  before it had a message.
- `koto.client.starts`, counter, {start}: those starts. Labels `platform`,
  `version`, `refresh`.
- `koto.client.session.duration`, histogram, ms: picking a session until the
  first of its messages has come from koto; one shown before has its old messages
  on the screen at once. Label `what`: `open` (first time) or `switch`.
  A session without messages is not measured.
- `koto.client.send.duration`, histogram, ms: sending a message until it shows in
  the chat. Messages that wait for a running turn, have a video, or were sent
  before the last one showed, are not measured.
- `koto.client.reconnect.duration`, histogram, ms: connection lost until it is
  back.
- `koto.client.heap`, histogram, By: Go memory in use, one sample per batch.
- `koto.client.gc.pause`, histogram, ms: the longest garbage collection pause of
  each batch.
- `koto.client.gc.runs`, counter, {collection}: garbage collections.
- `koto.client.events`, counter, {event}: errors, warnings and crashes. Labels
  `client`, `event`, `level`.
- `koto.client.dropped`, counter, {event}: events a limit threw away. Label `by`:
  `client`, or `daemon` (counted in `koto.client.events`, but not logged).
- `koto.client.refused`, counter, {batch}: batches the daemon refused. Label
  `reason`: `rate`, `client`, `name`, `version`, `count`, `value`, `stack`.

The waits (start, session, send, reconnect) have the borders 50, 100, 250, 500,
1000, 2500, 5000, 10000, 30000. A wait over 5 minutes is not counted: a computer
slept.

The daemon records the frames of a bucket at their mean, so the buckets and the
sum are exact, and a single time is not kept.

### Label values

- `doing`: `idle`, `scrolling`, `typing`, `streaming` (an answer comes in),
  `opening` (a session).
- `chat`, messages in the open chat: `none`, `under_100`, `under_1000`,
  `under_5000`, `from_5000`.
- `platform`: `android`, `ios`, `linux`, `macos`, `windows`, `other_platform`.
- `refresh`: `hz_60`, `hz_90`, `hz_120`, `other_refresh`, `unknown`. It is told
  from the pace of the frames while the user scrolls. The batch of a start is
  often too early for that and says `unknown`.
- `version`: at most 8 different ones per run of the daemon, then `other`.

## Logs

Subsystem `client`, one record per kind of event and batch. As with every log of
the daemon the body (`koto web client: <event>`) is only exported with
`KOTO_OTEL_CAPTURE_CONTENT=1`; the attributes below have all of it. A crash
is told by the next start of the client.

- Attributes: `client`, `layout`, `platform`, `version`, `event`, `level`
  (`error`, `warn`, `crash`), `count` (how often since the last batch).
- A crash also has `exception.type` (the event) and `exception.stacktrace`, and
  severity error.

Events:

- error: `load_failed` (list of sessions), `subscribe_failed` (opening a
  session), `send_failed`, `interrupt_failed`, `image_failed`, `video_failed`,
  `file_failed`, `config_failed` (settings of a group), `session_failed`
  (creating or deleting one), `daemon_error` (an error koto-web passed on)
- warn: `link_lost`, `logged_out`
- crash: `panic_nil`, `panic_index`, `panic_map`, `panic_type`, `panic_other`

A crash is caught in drawing and in what runs on the UI thread. A panic in a
background goroutine ends the client without a record.

## Limits

A client is not trusted, also after the login.

- Client: a batch 10 seconds after the start, then one a minute if there is
  something to tell. At most 20000 frames, 60 waits and 4 crashes per batch;
  equal errors are counted, not repeated. Numbers that do not get through are
  dropped, errors wait for the next batch.
- koto-web: login (cookie and secret) and same origin, 64 KiB per batch (413),
  only known names and values in range (400), per login 5 batches at once and then
  one each 5 seconds (429). The log takes 60 lines at once, then one a second.
  A batch is no use of the login: it does not make it last longer.
- Daemon: 64 rows of frames, 64 waits, 32 events, 40 stack frames of 160 bytes,
  20000 frames per batch (`InvalidArgument`); 20 batches at once, then 2 a second
  (`ResourceExhausted`); 60 log records at once, then one a second.
- One bad entry refuses the whole batch, and the refusal does not repeat it.
