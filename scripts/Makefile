GO ?= go
OUT ?= dist

# 开发构建的规范入口：scripts/Makefile。scripts/build.sh 与 scripts/build.ps1
# 是各平台便捷包装，go build 参数须与本文件保持一致。
#
# 本文件位于 scripts/，项目根目录是它的上一级；无论从哪里调用 make，
# 都先切到仓库根目录再执行。
ROOT := $(abspath $(dir $(lastword $(MAKEFILE_LIST)))..)

LOCAL_GOOS := $(shell $(GO) env GOOS)
ifeq ($(LOCAL_GOOS),windows)
EXE := .exe
endif

.PHONY: build host test vet cross clean

build: host

host:
	cd $(ROOT) && CGO_ENABLED=0 $(GO) build -trimpath -buildvcs=false -ldflags "-s -w" \
		-o $(OUT)/relaybot$(EXE) ./cmd/relaybot

# Plugins are no longer built from this repository: the in-tree plugins/ tree
# was removed and the plugin sources live in the sibling plugins repository.
# Plugins are installed as packages from the panel (script plugins run in the
# JS runtime), so there is nothing for this Makefile to compile or copy.

test:
	cd $(ROOT) && $(GO) test ./...

vet:
	cd $(ROOT) && $(GO) vet ./...

# Cross-compile the host for the three supported desktop platforms. Golem Core
# itself is downloaded per platform; it is not part of the host binary.
cross:
	cd $(ROOT) && CGO_ENABLED=0 GOOS=windows GOARCH=amd64 $(GO) build -trimpath -buildvcs=false \
		-ldflags "-s -w" -o $(OUT)/cross/windows-amd64/relaybot.exe ./cmd/relaybot
	cd $(ROOT) && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -buildvcs=false \
		-ldflags "-s -w" -o $(OUT)/cross/linux-amd64/relaybot ./cmd/relaybot
	cd $(ROOT) && CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -buildvcs=false \
		-ldflags "-s -w" -o $(OUT)/cross/darwin-arm64/relaybot ./cmd/relaybot

clean:
	rm -rf $(ROOT)/$(OUT)
