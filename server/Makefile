.PHONY: dev dev-full local local-build embed-frontend check-env build clean test ci ci-frontend hooks build-linux build-frontend deploy deploy-backend deploy-frontend deploy-only help logs db-pull db-import entity-gc entity-gc-local build-entity-gc restart

# 远端 ssh 执行时 source 用户环境变量（非交互 ssh 不会自动 source）
REMOTE_ENV = for f in ~/.zshrc ~/.zprofile ~/.bashrc ~/.bash_profile; do source "$$f" 2>/dev/null || true; done;
# 同上，但用于 ssh "双引号命令"：$f 要留给远端展开
REMOTE_ENV_DQ = for f in ~/.zshrc ~/.zprofile ~/.bashrc ~/.bash_profile; do . \"\$$f\" 2>/dev/null || true; done;

# 服务器配置
SERVER_USER=${DEPLOY_USER}
SERVER_HOST=${DEPLOY_HOST}
# 部署路径写在 .env（DEPLOY_PATH），不入库。未设置时任何用到它的目标直接报错，
# 避免路径为空导致 scp 传到服务器根目录。
DEPLOY_PATH := $(shell [ -f .env ] && . ./.env >/dev/null 2>&1; printf '%s' "$$DEPLOY_PATH")
SERVER_PATH = $(if $(DEPLOY_PATH),$(DEPLOY_PATH),$(error 请在 server/.env 设置 DEPLOY_PATH=/服务器上的项目路径))
# 线上 nginx 配置副本不入库（含域名/路径），本地有才归档
NGINX_CONF ?= nginx-helper.conf
BINARY=xhan-helper
OUTPUT_DIR=dist
FRONTEND_DIR=../front-end

# 默认：显示帮助
help:
	@echo "可用的 make 命令："
	@echo "  make dev            - 本地开发模式启动（dev环境，使用MySQL）"
	@echo "  make local          - 本地部署模式启动（local环境，使用SQLite：xhanHelper/ :18923）"
#	@echo "  make local-dev      - 本地 dev 沙盒（xhanHelper-dev/ :18924，与 prod 隔离）"
	@echo "  make local-build    - 编译本地版二进制（app 打包用）"
	@echo "  make dev-full       - 同时启动前后端开发服务器"
	@echo "  make build          - 本地编译（当前系统）"
	@echo "  make build-linux    - 交叉编译 Linux amd64 版本（用于阿里云服务器）"
	@echo "  make build-frontend - 构建前端静态文件"
	@echo "  make ci             - 后端 build/vet/test（pre-push 硬门禁）"
	@echo "  make ci-frontend    - 前端 test/build"
	@echo "  make hooks          - 启用 .githooks/pre-push"
	@echo "  make deploy         - 一键部署：编译前后端 + 上传 + 健康检查/自动回滚"
	@echo "  make deploy-backend - 仅部署后端（编译 + 上传 + 重启）"
	@echo "  make deploy-frontend- 仅部署前端（构建 + 上传）"
	@echo "  make deploy-only    - 仅上传已编译的二进制和conf（不重新编译）"
	@echo "  make db-pull        - 导出线上数据库并拉到本地 data/ 目录"
	@echo "  make db-import      - 仅导入本地最新 dump（不联网，用于下载后导入失败重跑）"
	@echo "  make entity-gc      - 远端清理孤儿派生数据（默认 dry-run；ARGS=\"--write\" 落库）"
	@echo "  make profile-rebuild - 本地画像重建（默认 dry-run；ARGS=\"--write\" 落库）"
	@echo "  make entity-gc-local - 本地清理（默认 dev 沙盒库；ARGS=\"--purge-cancelled --write\" 硬删取消态笔记）"
	@echo "  make restart        - 重启远端服务"
	@echo "  make logs           - 实时查看远程服务器日志 (tail -f)"
	@echo "  make clean          - 清理编译产物"

# 启动开发服务器
dev: check-env
	@echo "=== 启动 xhanHelper 开发服务器 (dev → MySQL) ==="
	@mkdir -p logs
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	go run ./cmd/xhan-helper/ 2>&1 | tee logs/dev-$$(date +%Y-%m-%d).log

# 启动本地版服务（local → SQLite @ Application Support）
# XHAN_LOCAL_TOKEN 缺省给个开发用令牌；正式由 app 生成随机值经 env 注入
local: check-env
	@echo "=== 启动本地服务 (local → SQLite @ ~/Library/Application Support/xhanHelper) ==="
	@mkdir -p logs
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	export XHAN_LOCAL_TOKEN="$${XHAN_LOCAL_TOKEN:-prod:local-dev-token}"; \
	echo "  local_token: $$XHAN_LOCAL_TOKEN"; \
	APP_ENV=local go run ./cmd/xhan-helper/ 2>&1 | tee logs/local-$$(date +%Y-%m-%d).log

# 2026-11-27 暂停维护 local-dev 本地 SQLite 沙盒（开发统一用 make dev-full）
# 启动本地 dev 沙盒（local.dev → SQLite @ xhanHelper-dev，端口 18924；与 prod 隔离）
# local-dev: check-env
# 	@echo "=== 启动本地 dev 沙盒 (local.dev → SQLite @ ~/Library/Application Support/xhanHelper-dev, :18924) ==="
# 	@mkdir -p logs
# 	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
# 	export XHAN_LOCAL_TOKEN="$${XHAN_LOCAL_TOKEN:-dev:local-dev-token}"; \
# 	echo "  local_token: $$XHAN_LOCAL_TOKEN"; \
# 	APP_ENV=local.dev go run ./cmd/xhan-helper/ 2>&1 | tee logs/local-dev-$$(date +%Y-%m-%d).log

# 把前端构建产物拷进 Go 内嵌目录
embed-frontend:
	@if [ ! -d $(FRONTEND_DIR)/dist ]; then echo "❌ 先跑 make build-frontend"; exit 1; fi
	@echo "=== 拷贝前端 dist → internal/web/dist ==="
	@rm -rf internal/web/dist
	@mkdir -p internal/web/dist
	@cp -R $(FRONTEND_DIR)/dist/. internal/web/dist/
	@touch internal/web/dist/.gitkeep

# 编译本地版二进制（app 打包用；依赖已嵌入的前端）
local-build: embed-frontend
	@echo "=== 编译本地版二进制 ==="
	@mkdir -p $(OUTPUT_DIR)
	go build -o $(OUTPUT_DIR)/$(BINARY) ./cmd/xhan-helper/

# 同时启动前后端开发服务器
# 桌面开发用 http（客户端里 web 面板写死 http://localhost:5173）；
# 手机验收要 https，手动跑 `cd front-end && npm run dev`（有 .certs/ 就自动 https）
dev-full: check-env
	@echo "=== 启动前后端开发环境 ==="
	@mkdir -p logs
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	LOG="logs/dev-$$(date +%Y-%m-%d).log"; \
	echo "  日志文件: $$LOG"; \
	go run ./cmd/xhan-helper/ >> "$$LOG" 2>&1 & \
	BPID=$$!; \
	(cd $(FRONTEND_DIR) && VITE_DEV_HTTP=1 npm run dev) & \
	FPID=$$!; \
	sleep 2; \
	echo "  后端: http://localhost:8080"; \
	echo "  前端: http://localhost:5173"; \
	echo "  Ctrl+C 停止所有服务"; \
	trap "kill $$BPID $$FPID 2>/dev/null; true" INT TERM; \
	tail -f "$$LOG"

# 检查必要的环境变量
check-env:
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	ok=true; \
	if [ -z "$$LLM_API_KEY" ]; then \
		echo "❌ LLM_API_KEY 未设置"; \
		echo "   export LLM_API_KEY=\"your-doubao-api-key\""; \
		ok=false; \
	fi; \
	if [ "$$APP_ENV" = "prod" ] && [ -z "$$XHAN_HELPER_DB_PASSWORD" ]; then \
		echo "❌ XHAN_HELPER_DB_PASSWORD 未设置 (prod 环境需要)"; \
		echo "   在 server/.env 或环境变量里设置"; \
		ok=false; \
	fi; \
	if [ -z "$$EMBEDDING_API_KEY" ]; then \
		echo "💡 EMBEDDING_API_KEY 未设置，向量检索功能不可用"; \
		echo "   export EMBEDDING_API_KEY=\"your-ark-api-key\""; \
	fi; \
	if ! $$ok; then \
		echo ""; \
		echo "环境变量检查未通过，请补齐后重试"; \
		exit 1; \
	fi; \
	if [ -z "$$APP_ENV" ]; then \
		echo "💡 APP_ENV 未设置，默认使用 dev (MySQL)"; \
	fi; \
	echo "✅ 环境变量检查通过"

# API 自动化测试
# test target 暂时停用（脚本/测试库长期不可用）。启用前请先修复 scripts/api-test.sh 与测试数据库残留问题。
# test: check-env
# 	@echo "=== 单元测试 ==="
# 	@go test ./... -timeout 30s || exit 1
# 	@echo "=== 编译 ==="
# 	@go build -o /tmp/xhan-test-server ./cmd/xhan-helper/ || exit 1
# 	@echo "=== 备份数据库 ==="
# 	@mkdir -p data
# 	@if [ -f data/xhan_helper.db ]; then \
# 		mv data/xhan_helper.db data/xhan_helper.db.backup; \
# 		echo "   ✓ 已备份: data/xhan_helper.db.backup"; \
# 	fi
# 	@echo "=== 启动测试服务器 (APP_ENV=test, SQLite) ==="
# 	@APP_ENV=test /tmp/xhan-test-server &
# 	@sleep 2
# 	@echo "=== 运行 API 测试 ==="
# 	@bash scripts/api-test.sh; EXIT=$$?
# 	@echo ""
# 	@echo "=== 停止测试服务器 ==="
# 	@kill $$(lsof -ti:8080) 2>/dev/null || true
# 	@rm -f /tmp/xhan-test-server
# 	@echo "=== 恢复数据库 ==="
# 	@if [ -f data/xhan_helper.db.backup ]; then \
# 		mv data/xhan_helper.db.backup data/xhan_helper.db; \
# 		echo "   ✓ 已恢复"; \
# 	else \
# 		rm -f data/xhan_helper.db; \
# 		echo "   ✓ 已清理测试数据库"; \
# 	fi
# 	@exit $$EXIT

# 硬门禁：本地和 pre-push 共用；替代已停用的 make test
ci:
	go build ./...
	go vet ./...
	go test ./... -count=1

ci-frontend:
	cd $(FRONTEND_DIR) && npm test
	cd $(FRONTEND_DIR) && npm run build

# 把仓库内的 pre-push 装到 Git hooks 目录（保留本机已有的 pre-commit）
hooks:
	@if [ "$$(git config --get core.hooksPath || true)" = ".githooks" ]; then \
		git config --unset core.hooksPath; \
	fi
	@HOOKS=$$(git rev-parse --path-format=absolute --git-path hooks); \
	mkdir -p "$$HOOKS"; \
	cp ../.githooks/pre-push "$$HOOKS/pre-push"; \
	chmod +x "$$HOOKS/pre-push"; \
	echo "✅ pre-push 已启用（$$HOOKS/pre-push，已有 pre-commit 保留）"

# 导出线上数据库并拉到本地
db-pull:
	@if [ -f .env ]; then . ./.env; fi; \
	if [ -z "$$DEPLOY_USER" ] || [ -z "$$DEPLOY_HOST" ]; then \
		echo "❌ 请先设置 .env 文件: DEPLOY_USER=xxx DEPLOY_HOST=xxx"; \
		echo "   参考 .env.example"; \
		exit 1; \
	fi; \
	U=$$DEPLOY_USER; H=$$DEPLOY_HOST; P=$(SERVER_PATH); \
	echo "========================================"; \
	echo "       导出线上数据库"; \
	echo "========================================"; \
	echo "1/2 上传 dump 脚本 + 远程执行导出（临时目录）..."; \
	scp scripts/dump-db.sh $$U@$$H:$$P/scripts/dump-db.sh; \
	ssh $$U@$$H "chmod +x $$P/scripts/dump-db.sh && cd $$P && bash scripts/dump-db.sh /tmp/xhan-helper-dump 1"; \
	echo ""; \
	echo "2/2 拉取最新 dump 到本地..."; \
	bash scripts/pull-mysqldump.sh

# 仅导入本地最新 dump（不联网）
db-import:
	@echo "========================================"
	@echo "       仅导入本地最新 dump（不联网）"
	@echo "========================================"
	@LOCAL_ONLY=1 bash scripts/pull-mysqldump.sh

# 编译并上传 entity-gc 工具
build-entity-gc:
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	U=$$DEPLOY_USER; H=$$DEPLOY_HOST; P=$(SERVER_PATH); \
	mkdir -p $(OUTPUT_DIR); \
	GOOS=linux GOARCH=amd64 go build -o $(OUTPUT_DIR)/entity-gc ./cmd/entity-gc/; \
	scp $(OUTPUT_DIR)/entity-gc $$U@$$H:$$P/entity-gc.tmp; \
	ssh $$U@$$H "cd $$P && mv entity-gc.tmp entity-gc && chmod +x entity-gc"; \
	echo "✅ 已上传 entity-gc"

# 远端清理孤儿派生数据（默认 dry-run；ARGS="--write" 落库）
entity-gc: build-entity-gc
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	ssh $$DEPLOY_USER@$$DEPLOY_HOST '$(REMOTE_ENV) cd $(SERVER_PATH) && APP_ENV=prod ./entity-gc $(ARGS)'

# 本地清理（默认 dev 沙盒库；prod 需显式 APP_ENV=local + CONFIRM_PROD=yes）
# ARGS: --write 落库；--purge-cancelled 硬删取消态笔记。例：
#   make entity-gc-local ARGS="--purge-cancelled"                    # dry-run（dev）
#   make entity-gc-local APP_ENV=local CONFIRM_PROD=yes ARGS="--purge-cancelled --write"
entity-gc-local:
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	E=$${APP_ENV:-local.dev}; \
	echo "=== entity-gc 本地（APP_ENV=$$E）==="; \
	APP_ENV=$$E go run ./cmd/entity-gc/ $(ARGS)

# 画像一次性重建（docs/design/user-profile-v2 §6.3）。默认 dry-run；落库 ARGS="--write"。
# 自动加载 .env（直接 go run 会因 ${XHAN_HELPER_ADMIN} 等未注入而拒绝启动）；多用户需 ARGS="--user <id>"。
.PHONY: profile-rebuild
profile-rebuild:
	@if [ -f .env ]; then set -a; . ./.env; set +a; fi; \
	E=$${APP_ENV:-dev}; \
	echo "=== profile-rebuild（APP_ENV=$$E，默认 dry-run）==="; \
	APP_ENV=$$E go run ./cmd/profile-rebuild/ $(ARGS)

# 重启远端服务
restart:
	@if [ -f .env ]; then . ./.env; fi; \
	ssh $$DEPLOY_USER@$$DEPLOY_HOST "cd $(SERVER_PATH) && bash scripts/control-xhan-helper.sh"

# 编译生产二进制
build:
	go build -o xhan-helper ./cmd/xhan-helper/

# 编译 topic 修复工具 (Linux amd64)
build-topic-fix:
	@if [ -f .env ]; then . ./.env; fi; \
	U=$$DEPLOY_USER; H=$$DEPLOY_HOST; P=$(SERVER_PATH); \
	mkdir -p $(OUTPUT_DIR); \
	GOOS=linux GOARCH=amd64 go build -o $(OUTPUT_DIR)/topic-fix ./cmd/topic-fix/; \
	scp $(OUTPUT_DIR)/topic-fix $$U@$$H:$$P/topic-fix.tmp; \
	ssh $$U@$$H "cd $$P && mv topic-fix.tmp topic-fix && chmod +x topic-fix"; \
	echo "✅ 上传完成，SSH 上去运行: APP_ENV=prod LLM_API_KEY=xxx ./topic-fix"

# 编译概念回填工具 (Linux amd64)
build-backfill:
	@if [ -f .env ]; then . ./.env; fi; \
	U=$$DEPLOY_USER; H=$$DEPLOY_HOST; P=$(SERVER_PATH); \
	mkdir -p $(OUTPUT_DIR); \
	GOOS=linux GOARCH=amd64 go build -o $(OUTPUT_DIR)/concept-backfill ./cmd/concept-backfill/; \
	scp $(OUTPUT_DIR)/concept-backfill $$U@$$H:$$P/concept-backfill.tmp; \
	ssh $$U@$$H "cd $$P && mv concept-backfill.tmp concept-backfill && chmod +x concept-backfill"; \
	echo "✅ 上传完成，SSH 上去运行: APP_ENV=prod LLM_API_KEY=xxx EMBEDDING_API_KEY=xxx ./concept-backfill"

# 编译记忆重建工具 (Linux amd64)
build-rebuild:
	@if [ -f .env ]; then . ./.env; fi; \
	U=$$DEPLOY_USER; H=$$DEPLOY_HOST; P=$(SERVER_PATH); \
	mkdir -p $(OUTPUT_DIR); \
	GOOS=linux GOARCH=amd64 go build -o $(OUTPUT_DIR)/memory-rebuild ./cmd/memory-rebuild/; \
	scp $(OUTPUT_DIR)/memory-rebuild $$U@$$H:$$P/memory-rebuild.tmp; \
	ssh $$U@$$H "cd $$P && mv memory-rebuild.tmp memory-rebuild && chmod +x memory-rebuild"; \
	echo "✅ 上传完成，SSH 上去运行: APP_ENV=prod LLM_API_KEY=xxx EMBEDDING_API_KEY=xxx ./memory-rebuild"

# 交叉编译 Linux amd64
build-linux:
	@echo "=== 交叉编译 Linux amd64 ==="
	@mkdir -p $(OUTPUT_DIR)
	GOOS=linux GOARCH=amd64 go build -o $(OUTPUT_DIR)/$(BINARY) ./cmd/xhan-helper/
	@echo "编译完成: $(OUTPUT_DIR)/$(BINARY)"

# 构建前端
build-frontend:
	@echo "=== 构建前端 ==="
	@cd $(FRONTEND_DIR) && npm run build
	@echo "构建完成: $(FRONTEND_DIR)/dist/"

# 一键部署：前端 + 后端
deploy: build-frontend build-linux
	@bash scripts/deploy-remote.sh full

# 仅部署后端
deploy-backend: build-linux
	@bash scripts/deploy-remote.sh backend

# 仅部署前端
deploy-frontend: build-frontend
	@if [ -f .env ]; then . ./.env; fi; \
	if [ -z "$$DEPLOY_USER" ] || [ -z "$$DEPLOY_HOST" ]; then \
		echo "❌ 请先设置 .env 文件: DEPLOY_USER=xxx DEPLOY_HOST=xxx"; \
		exit 1; \
	fi; \
	U=$$DEPLOY_USER; H=$$DEPLOY_HOST; \
	echo "========================================"; \
	echo "       部署前端到阿里云服务器"; \
	echo "========================================"; \
	scp -r $(FRONTEND_DIR)/dist $$U@$$H:$(SERVER_PATH)/front-end/ ; \
	echo ""; \
	echo "✅ 前端部署完成！"


# 仅上传 + 重启（不重新编译）
deploy-only:
	@bash scripts/deploy-remote.sh only

# 实时查看远程日志（systemd 下走 journald，否则 tail 现有文件）
logs:
	@if [ -f .env ]; then . ./.env; fi; \
	U=$$DEPLOY_USER; H=$$DEPLOY_HOST; \
	ssh $$U@$$H "if systemctl cat xhan-helper.service >/dev/null 2>&1; then journalctl -u xhan-helper -f -n 200; else tail -f $(SERVER_PATH)/logs/xhan-helper-\$$(date +%Y-%m-%d).log; fi"

# 清理
clean:
	rm -f xhan-helper
	rm -rf $(OUTPUT_DIR)
	rm -rf $(FRONTEND_DIR)/dist
	rm -rf internal/web/dist
	mkdir -p internal/web/dist
	touch internal/web/dist/.gitkeep
	rm -f data/xhan_helper.db
