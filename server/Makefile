.PHONY: dev embed-frontend check-env build clean ci ci-frontend cover hooks build-linux build-frontend deploy deploy-backend deploy-frontend help logs db-pull db-import restart

# 部署路径写在 .env（DEPLOY_PATH），不入库。未设置时任何用到它的目标直接报错，
# 避免路径为空导致 scp 传到服务器根目录。
DEPLOY_PATH := $(shell [ -f .env ] && . ./.env >/dev/null 2>&1; printf '%s' "$$DEPLOY_PATH")
SERVER_PATH = $(if $(DEPLOY_PATH),$(DEPLOY_PATH),$(error 请在 server/.env 设置 DEPLOY_PATH=/服务器上的项目路径))
BINARY=xhan-helper
OUTPUT_DIR=dist
FRONTEND_DIR=../front-end
# 覆盖率 ratchet 阈值：只升不降，最终 80。口径见 docs/design/coverage-80/design.md。
COVER_MIN ?= 80

# 默认：显示帮助
help:
	@echo "可用的 make 命令："
	@echo "  make dev            - 本地开发（后端 :8080 + 前端 :5173，Ctrl+C 一起停）"
	@echo "  make build          - 本地编译（当前系统）"
	@echo "  make build-linux    - 交叉编译 Linux amd64 版本（用于阿里云服务器）"
	@echo "  make build-frontend - 构建前端静态文件"
	@echo "  make ci             - 后端 build/vet/覆盖率（pre-push 硬门禁，固定 TZ=UTC）"
	@echo "  make cover          - 后端覆盖率（低于 COVER_MIN 则失败）"
	@echo "  make ci-frontend    - 前端 test/build"
	@echo "  make hooks          - 启用 .githooks/pre-push"
	@echo "  make deploy         - 一键部署：编译前后端 + 上传 + 健康检查/自动回滚"
	@echo "  make deploy-backend - 仅部署后端（编译 + 上传 + 重启）"
	@echo "  make deploy-frontend - 仅部署前端（构建 + 上传）"
	@echo "  make db-pull        - 导出线上数据库并拉到本地 data/ 目录"
	@echo "  make db-import      - 仅导入本地最新 dump（不联网，用于下载后导入失败重跑）"
	@echo "  make restart        - 重启远端服务"
	@echo "  make logs           - 实时查看远程服务器日志 (tail -f)"
	@echo "  make clean          - 清理编译产物"

# 启动本地开发（后端 + 前端 dev server）
# 桌面开发用 http（客户端里 web 面板写死 http://localhost:5173）；
# 手机验收要 https，手动跑 `cd front-end && npm run dev`（有 .certs/ 就自动 https）
dev: check-env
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

# 把前端构建产物拷进 Go 内嵌目录（app 打包脚本用）
embed-frontend:
	@if [ ! -d $(FRONTEND_DIR)/dist ]; then echo "❌ 先跑 make build-frontend"; exit 1; fi
	@echo "=== 拷贝前端 dist → internal/web/dist ==="
	@rm -rf internal/web/dist
	@mkdir -p internal/web/dist
	@cp -R $(FRONTEND_DIR)/dist/. internal/web/dist/
	@touch internal/web/dist/.gitkeep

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

# 硬门禁：本地和 pre-push 共用（原 make test 已移除）
ci:
	go build ./...
	go vet ./...
	$(MAKE) cover

# 覆盖率：只统计 internal（cmd 一次性工具不计入产品覆盖）。
# PATH 前置 GOROOT/bin 规避 Homebrew go 1.25.5 与项目 1.26 在 -cover 子进程里混用。
cover:
	@mkdir -p data
	@TZ=UTC PATH="$$(go env GOROOT)/bin:$$PATH" go test ./... -count=1 -coverprofile=data/coverage.out
	@python3 scripts/cover-report.py data/coverage.out --min $(COVER_MIN)

ci-frontend:
	node ../scripts/design-tokens.mjs --check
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

# 重启远端服务
restart:
	@if [ -f .env ]; then . ./.env; fi; \
	ssh $$DEPLOY_USER@$$DEPLOY_HOST "cd $(SERVER_PATH) && bash scripts/control-xhan-helper.sh"

# 编译生产二进制
build:
	go build -o xhan-helper ./cmd/xhan-helper/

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
