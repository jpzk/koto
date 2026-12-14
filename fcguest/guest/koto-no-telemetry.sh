# koto: disable telemetry, error reporting, feedback surveys and update checks
# for claude code, pi, codex and npm tools in every login shell. Keep in sync
# with noTelemetryEnv (fcguest/main.go) and claude-managed-settings.json.
export DISABLE_TELEMETRY=1
export DISABLE_ERROR_REPORTING=1
export DISABLE_BUG_COMMAND=1
export DISABLE_FEEDBACK_COMMAND=1
export CLAUDE_CODE_DISABLE_FEEDBACK_SURVEY=1
export CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1
export DISABLE_AUTOUPDATER=1
export DISABLE_UPDATES=1
export DISABLE_GROWTHBOOK=1
export CLAUDE_CODE_DISABLE_FEATURE_FLAGS=1
export CLAUDE_CODE_ENABLE_TELEMETRY=0
export DO_NOT_TRACK=1
export NO_UPDATE_NOTIFIER=1
