BASE_IMAGE ?= mcr.microsoft.com/devcontainers/base:bookworm

SHELL_SCRIPTS := \
	src/agent-dev/install.sh \
	src/agent-dev/post-create.sh \
	src/agent-dev/github-auth-lib.sh \
	src/agent-dev/agent-github-auth \
	src/agent-dev/agent-github-credential \
	src/agent-dev/auth-bin/gh \
	src/agent-dev/auth-bin/git \
	scripts/check-release-version.sh \
	scripts/build-dispatcher.sh \
	test/agent-dev/test.sh \
	test/release-version-check.sh

.PHONY: validate test dispatcher-build

validate:
	jq -e . src/agent-dev/devcontainer-feature.json >/dev/null
	bash -n $(SHELL_SCRIPTS)
	shellcheck $(SHELL_SCRIPTS)
	bash test/release-version-check.sh
	cd src/agent-dev/dispatcher-go && CGO_ENABLED=0 GOTOOLCHAIN=local go test -v ./...
	cd src/agent-dev/dispatcher-go && CGO_ENABLED=0 GOTOOLCHAIN=local go vet ./...

dispatcher-build:
	bash scripts/build-dispatcher.sh

test: validate dispatcher-build
	devcontainer features test -f agent-dev --remote-user vscode -i $(BASE_IMAGE) .
