#!/bin/sh
# Release helper for the multi-module repository. See AGENTS.md, "Releasing".
#
#   scripts/release.sh prepare v0.2.0   point the modules at each other's v0.2.0
#   scripts/release.sh tag v0.2.0       tag every module at HEAD and push the tags
#
# All modules are released together, under one version, from one commit.
set -eu

MODULE=github.com/ifzenelse-team/gosei
# Directories of the Go modules; "." is the core.
DIRS=". web rpc data data/gormdb cache/redis events/nats auth/session cmd/gosei"

usage() {
	sed -n '2,7p' "$0" | sed 's/^# \{0,1\}//'
	exit 2
}

[ $# -eq 2 ] || usage
action=$1
version=$2
echo "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$' || {
	echo "release: version must look like v1.2.3, got \"$version\"" >&2
	exit 2
}
cd "$(dirname "$0")/.."

tag_of() { # the tag name of the module in directory $1
	if [ "$1" = "." ]; then echo "$version"; else echo "$1/$version"; fi
}

case $action in
prepare)
	# Every requirement of one gosei module on another is set to the
	# version being released. The replace directives stay: they make the
	# modules build against each other inside the repository and are
	# ignored by everyone who depends on a module.
	for dir in $DIRS; do
		for dep in $(cd "$dir" && go mod edit -json | grep -o "\"$MODULE[^\"]*\"" | tr -d '"' | sort -u); do
			own=$(cd "$dir" && go mod edit -json | sed -n 's/.*"Path": "\(.*\)".*/\1/p' | head -1)
			[ "$dep" = "$own" ] && continue
			(cd "$dir" && go mod edit -require="$dep@$version")
		done
	done
	echo "Requirements set to $version. Review the diff, update CHANGELOG.md, commit, open a pull request."
	;;
tag)
	[ "$(git rev-parse --abbrev-ref HEAD)" = "main" ] || {
		echo "release: tags are created on main only" >&2
		exit 1
	}
	[ -z "$(git status --porcelain)" ] || {
		echo "release: the working tree is not clean" >&2
		exit 1
	}
	git fetch -q origin main
	[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || {
		echo "release: local main differs from origin/main" >&2
		exit 1
	}
	# A module that still requires another gosei module at a different
	# version would be released broken.
	if grep -En "^[[:space:]]*(require[[:space:]]+)?$MODULE[^[:space:]]* v" $(for d in $DIRS; do echo "$d/go.mod"; done) | grep -v " $version\$"; then
		echo "release: the lines above do not require $version; run \"scripts/release.sh prepare $version\" first" >&2
		exit 1
	fi
	tags=""
	for dir in $DIRS; do
		tag=$(tag_of "$dir")
		git tag -a "$tag" -m "$tag"
		tags="$tags $tag"
	done
	# shellcheck disable=SC2086
	git push origin $tags

	# Ask the module proxy for every module at the new version, so that the
	# release is there when the first user comes: until a version has been
	# requested once, the proxy does not know it exists.
	probe=$(mktemp -d)
	trap 'rm -rf "$probe"' EXIT
	(cd "$probe" && go mod init probe >/dev/null 2>&1)
	for dir in $DIRS; do
		modpath=$MODULE
		[ "$dir" = "." ] || modpath=$MODULE/$dir
		attempt=0
		until (cd "$probe" && GOWORK=off GOFLAGS=-mod=mod GOPROXY=https://proxy.golang.org go list -m "$modpath@$version" >/dev/null 2>&1); do
			attempt=$((attempt + 1))
			if [ "$attempt" -ge 12 ]; then
				echo "release: the module proxy does not serve $modpath@$version; the tags are pushed, check the release by hand" >&2
				exit 1
			fi
			sleep 5
		done
		echo "  the proxy serves $modpath@$version"
	done
	echo "Released:$tags"
	;;
*)
	usage
	;;
esac
