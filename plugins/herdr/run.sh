#!/bin/sh
# @file plugins/herdr/run.sh
# @brief Forward Herdr plugin commands to the installed Herdarchy CLI.

bin=$(command -v herdarchy 2>/dev/null || true)
if [ -z "$bin" ] && [ -x "${HOME}/.local/bin/herdarchy" ]; then
	bin="${HOME}/.local/bin/herdarchy"
fi
[ -n "$bin" ] || exit 0
exec "$bin" "$@"
