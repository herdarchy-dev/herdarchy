.PHONY: check fmt-check vet test build fmt signoff docs-gen docs-build docs-serve

TEST_FLAGS ?= -race

# check runs every check that CI runs.
check: fmt-check vet test

fmt-check:
	@unformatted="$$(gofmt -l .)"; \
	if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi

vet:
	go vet ./...

test:
	go test $(TEST_FLAGS) ./...

build:
	go build -o bin/herdarchy ./cmd/herdarchy

fmt:
	gofmt -w .

# signoff runs make check on this machine for the pushed head of the current
# branch and records the result as the signoff/local commit status. CI covers
# Linux, so run it on a Mac. It stops if HEAD or any tracked or untracked file
# changed while make check ran. The recipe calls make by name: make runs a line
# that refers to the MAKE variable even under -n, and make -n signoff must
# not record a signoff.
signoff:
	@set -e; \
	sha=$$(git rev-parse HEAD); \
	test -z "$$(git status --porcelain --untracked-files=all)" || \
		{ echo "signoff requires a clean worktree; commit first." >&2; exit 1; }; \
	upstream=$$(git rev-parse --abbrev-ref --symbolic-full-name '@{upstream}' 2>/dev/null) || \
		{ echo "signoff requires an upstream branch on origin; push with -u first." >&2; exit 1; }; \
	case "$$upstream" in origin/*) ;; *) \
		echo "signoff requires an upstream branch on origin, not $$upstream." >&2; exit 1;; esac; \
	git fetch --no-tags origin "$${upstream#origin/}"; \
	test "$$(git rev-parse '@{upstream}')" = "$$sha" || \
		{ echo "HEAD $$sha is not the pushed head of $$upstream; push it first." >&2; exit 1; }; \
	gh extension list | grep -q 'basecamp/gh-signoff' || \
		{ echo "signoff needs the gh-signoff extension: gh extension install basecamp/gh-signoff" >&2; exit 1; }; \
	make check; \
	test "$$(git rev-parse HEAD)" = "$$sha" || \
		{ echo "HEAD changed during make check; signoff stopped." >&2; exit 1; }; \
	test -z "$$(git status --porcelain --untracked-files=all)" || \
		{ echo "the worktree changed during make check; signoff stopped." >&2; exit 1; }; \
	gh signoff --commit "$$sha" local; \
	echo "signoff/local: make check passed for $$sha on $$(uname -sm). Not checked here: Linux, which CI covers."

docs-gen:
	go run ./cmd/docgen

docs-build: docs-gen
	hugo -s site --minify $(HUGO_FLAGS)

docs-serve: docs-gen
	hugo server -s site
