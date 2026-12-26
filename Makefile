.PHONY: setup check check-fast

setup: ## Install the exact versions from the lockfiles
	npm --prefix web ci
	go mod download

check: ## Everything, the same as CI
	@scripts/check.sh

check-fast: ## While working: fix, types and tests for what changed
	@scripts/check.sh --fast
