#!/bin/sh
# An example extension for rlock. rlock starts this program once for each
# call, with the kind of call as the first word. It needs only a POSIX shell,
# so it reads and writes JSON by hand. A real one uses a language that has JSON.
set -eu

state=${RLOCK_EXT_STATE:?this program is started by rlock}
last="$state/last"

# field prints a string field of the JSON on standard input.
field() {
	tr -d '\n' | sed -n 's/.*"'"$1"'"[[:space:]]*:[[:space:]]*"\([^"\\]*\)".*/\1/p'
}

greeting=$(printf '%s' "${RLOCK_EXT_SETTINGS:-}" | field greeting)
greeting=${greeting:-Hello}

# greet remembers the name and prints the greeting. A name that would need
# escaping in JSON is refused, which keeps the rest simple.
greet() {
	case $1 in
	'' | *[!A-Za-z0-9\ ._-]*)
		echo "a name is letters, digits, spaces, dots and dashes" >&2
		return 2
		;;
	esac
	printf '%s' "$1" >"$last.new"
	mv "$last.new" "$last"
	printf '%s, %s!' "$greeting" "$1"
}

known() {
	if [ -f "$last" ]; then cat "$last"; fi
}

case ${1:-} in
command)
	# rlock hello [-json] [name] arrives as: command hello [-json] [name]
	shift 2
	json=
	if [ "${1:-}" = -json ]; then
		json=1
		shift
	fi
	said=$(greet "${1:-world}") || exit 2
	if [ -n "$json" ]; then
		printf '{"greeting":"%s"}\n' "$said"
	else
		printf '%s\n' "$said"
	fi
	;;
tool)
	# The arguments are JSON on standard input, and the answer is JSON.
	name=$(field name)
	said=$(greet "${name:-world}")
	printf '{"greeting":"%s"}\n' "$said"
	;;
http)
	# One request of the dashboard page: {"method":..,"path":..,"body":{..}}
	request=$(cat)
	method=$(printf '%s' "$request" | field method)
	path=$(printf '%s' "$request" | field path)
	case "$method $path" in
	'GET last')
		printf '{"status":200,"body":{"last":"%s","greeting":"%s"}}\n' "$(known)" "$greeting"
		;;
	'POST greet')
		name=$(printf '%s' "$request" | field name)
		case $request in
		*'"name"'*) ;;
		*) name=world ;;
		esac
		if said=$(greet "$name" 2>/dev/null); then
			printf '{"status":200,"body":{"greeting":"%s"}}\n' "$said"
		else
			printf '{"status":400,"error":"a name is letters, digits, spaces, dots and dashes"}\n'
		fi
		;;
	*)
		printf '{"status":404,"error":"hello has no such request"}\n'
		;;
	esac
	;;
background)
	# Runs for as long as the dashboard does: it notes the time every few seconds.
	while :; do
		date +%s >"$state/alive"
		sleep "${2:-5}"
	done
	;;
*)
	echo "hello is an extension of rlock: put its folder beside config.json and switch it on" >&2
	exit 2
	;;
esac
