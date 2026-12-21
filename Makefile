GO ?= go
BIN := watchwhy
PKG := ./cmd/$(BIN)
MODULE := github.com/atop0914/watchwhy

# The version a release carries. `git describe --tags --exact-match` answers
# only when HEAD *is* a tag, which is exactly the question a release asks; on
# any other commit it prints nothing and this falls back to the sentinel "dev",
# which internal/version treats as "nothing was injected" and then asks the
# toolchain's recorded module version instead. A hardcoded release number here
# would be a second truth about the version, free to disagree with the tag.
VERSION ?= $(shell git describe --tags --exact-match 2>/dev/null || echo dev)

# Only the version is injected: `watchwhy version` prints one line,
# "watchwhy v1.0.0", with no commit or date on it — so there is no second place
# deciding how wide a commit hash is printed.
LDFLAGS := -X $(MODULE)/internal/version.Version=$(VERSION)

# The five targets a release must compile for. Windows and macOS are here to
# keep the "no inotify, refuse loudly" path honest: the reader is linux-only, so
# a build-tag mistake shows up as a failed cross-build instead of a silent empty
# report on somebody's laptop.
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

.PHONY: all fmt fmt-check vet test race lint deps-check build build-check docs-check fuzz bench release-check check clean

all: fmt-check vet test

fmt:
	gofmt -s -w $$(find . -name '*.go' -not -path './.git/*')

# A tree gofmt cannot parse is not "formatted". `out=$$(gofmt -l ...)` throws away
# both the exit status and stderr, so a syntax error would print "clean".
fmt-check:
	@tmp=$$(mktemp); \
	if ! gofmt -s -l $$(find . -name '*.go' -not -path './.git/*') >$$tmp 2>&1; then \
		echo "gofmt could not read the tree:"; sed 's/^/  /' $$tmp; rm -f $$tmp; exit 1; \
	fi; \
	if [ -s $$tmp ]; then \
		echo "unformatted:"; sed 's/^/  /' $$tmp; rm -f $$tmp; exit 1; \
	fi; \
	rm -f $$tmp
	@echo "gofmt: clean"

vet:
	$(GO) vet ./...

test:
	$(GO) test -count=1 ./...

race:
	$(GO) test -count=1 -race ./...

lint:
	golangci-lint run ./...

# Zero third-party dependencies is a promise, not a preference: it is what makes
# `go install` work with nothing but a Go toolchain.
deps-check:
	@n=$$($(GO) list -m all | tail -n +2 | wc -l | tr -d ' '); \
	echo "deps=$$n"; test "$$n" = "0"

build:
	$(GO) build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BIN) $(PKG)

# Compile-only across platforms: the failure this catches is a build tag that
# excludes every file, or a platform-only syscall in shared code.
build-check:
	@set -e; for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		printf 'build %-14s' "$$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 $(GO) build -trimpath -o /dev/null $(PKG); \
		echo "ok"; \
	done

# docs-check is fail closed on the test itself: a renamed or missing test makes
# `go test -run` exit 0 with "no tests to run", so the PASS line is required.
docs-check:
	@out=$$($(GO) test -count=1 -run '^TestRepositoryDocumentMatchesReport$$' -v ./internal/jsonschema 2>&1); \
	echo "$$out"; \
	echo "$$out" | grep -q -- '--- PASS: TestRepositoryDocumentMatchesReport'

# Bounded fuzzing of every Fuzz* target. `go test -fuzz` takes one target and
# one package per invocation, so both are discovered from the test files. The
# committed seed corpus under testdata/fuzz is what plain `make test` runs;
# this target adds FUZZTIME of generated input on top of it. Kept out of CI:
# like benchmarks, a long fuzz run is a development check, not a gate with a
# stable duration.
FUZZTIME ?= 20s
fuzz:
	@set -e; found=0; \
	for file in $$(grep -rlE '^func Fuzz[A-Za-z0-9_]+' --include='*_test.go' \
		--exclude-dir=.git --exclude-dir=.cache --exclude-dir=bin . | sort); do \
		dir=$${file%/*}; \
		for name in $$(sed -n 's/^func \(Fuzz[A-Za-z0-9_]*\).*/\1/p' "$$file"); do \
			printf 'fuzz %-20s %-24s %s\n' "$$name" "$$dir" "$(FUZZTIME)"; \
			$(GO) test -count=1 -run "^$$name$$" -fuzz "^$$name$$" -fuzztime=$(FUZZTIME) "$$dir"; \
			found=1; \
		done; \
	done; \
	if [ "$$found" = 0 ]; then echo "fuzz: no Fuzz targets found"; exit 1; fi

# Benchmarks are a development measurement, not a gate: a shared CI runner
# cannot tell a real regression from a noisy neighbour, and a wall-clock
# threshold in CI gets lowered until it only measures the runner. Every
# Benchmark* asserts its input parses to the expected shape before the timer
# starts, so a rejected fixture cannot be timed as a fast one. Discovered the
# same way as fuzz targets; run them with a fixed BENCHTIME and -count=1.
BENCHTIME ?= 200ms
bench:
	@set -e; pkgs=$$(grep -rlE '^func Benchmark[A-Za-z0-9_]+' --include='*_test.go' \
		--exclude-dir=.git --exclude-dir=.cache --exclude-dir=bin . | xargs -n1 dirname | sort -u); \
	if [ -z "$$pkgs" ]; then echo "bench: no benchmarks found"; exit 1; fi; \
	$(GO) test -run '^$$' -bench . -benchmem -benchtime=$(BENCHTIME) -count=1 $$pkgs

# The release-day gate: assertions about the tag, the CHANGELOG, the artifact
# built the way the Makefile builds a release, and the refs dev/main. Not in CI:
# before a tag exists it is supposed to fail, and a gate that has never been red
# has not been shown to check anything.
release-check:
	sh scripts/release-check.sh

check: fmt-check vet deps-check build-check docs-check test

clean:
	rm -rf bin
