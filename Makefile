BASE_IMAGE ?= mcr.microsoft.com/devcontainers/base:bookworm
.DEFAULT_GOAL := validate

GO_MODULE := src/agent-dev/dispatcher-go

SHELL_SCRIPTS := \
	.devcontainer/setup-go.sh \
	src/agent-dev/install.sh \
	src/agent-dev/post-create.sh \
	src/agent-dev/github-auth-lib.sh \
	src/agent-dev/agent-github-auth \
	src/agent-dev/agent-github-credential \
	src/agent-dev/auth-bin/gh \
	src/agent-dev/auth-bin/git \
	scripts/check-release-version.sh \
	scripts/build-dispatcher.sh \
	scripts/install-gitleaks.sh \
	scripts/scan-source.sh \
	test/agent-dev/test.sh \
	test/release-version-check.sh \
	test/skills-evidence.sh

.PHONY: validate test worker-check worker-container-check dispatcher-build dispatcher-check dispatcher-fmt dispatcher-race

worker-check:
	python3 -B -m unittest discover -v -s test -p test_worker.py

worker-container-check:
	docker pull $(BASE_IMAGE)
	WORKER_TEST_IMAGE=$(BASE_IMAGE) python3 -B -m unittest discover -v -s test -p test_worker.py -k ContainerTest

ifeq ($(GITHUB_ACTIONS),true)
validate: worker-container-check
endif

validate: worker-check dispatcher-check
	jq -e . src/agent-dev/devcontainer-feature.json >/dev/null
	bash -n $(SHELL_SCRIPTS)
	shellcheck $(SHELL_SCRIPTS)
	bash test/release-version-check.sh
	bash test/skills-evidence.sh
dispatcher-check:
	cd $(GO_MODULE) && test "$$(GOTOOLCHAIN=local go env GOVERSION)" = "go$$(awk '$$1 == "go" {print $$2}' go.mod)"
	cd $(GO_MODULE) && unformatted="$$(gofmt -l .)" && test -z "$$unformatted" || { printf 'gofmt required for:\n%s\n' "$$unformatted" >&2; exit 1; }
	cd $(GO_MODULE) && CGO_ENABLED=0 GOTOOLCHAIN=local go test -v ./...
	cd $(GO_MODULE) && CGO_ENABLED=0 GOTOOLCHAIN=local go vet ./...

# Race instrumentation is a validation tool, never part of release binaries.
dispatcher-race:
	cd $(GO_MODULE) && CGO_ENABLED=1 GOTOOLCHAIN=local GORACE=atexit_sleep_ms=0 go test -race -count=1 -v ./...
	cd $(GO_MODULE) && CGO_ENABLED=1 GOTOOLCHAIN=local GORACE=atexit_sleep_ms=0 go test -race -count=3 -run 'Test(DispatcherContainerLock|DetachedHandshakeRequiresAck|LauncherEOF|PRContinuationSameBranch|PRAdvanceLostResponse|BootstrapOneAdvance)' -v ./cmd/agent-dispatcher

dispatcher-fmt:
	cd $(GO_MODULE) && GOTOOLCHAIN=local go fmt ./...

dispatcher-build:
	bash scripts/build-dispatcher.sh

test: validate dispatcher-build
	devcontainer features test -f agent-dev --remote-user vscode -i $(BASE_IMAGE) .
