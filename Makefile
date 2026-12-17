# 根目录转发到 server/Makefile；所有目标在 server/ 下执行，.env 与相对路径不变
TARGETS := dev embed-frontend check-env build clean ci ci-frontend cover hooks \
           build-linux build-frontend deploy deploy-backend deploy-frontend \
           logs db-pull db-import restart

.PHONY: help $(TARGETS) uitest-clean
help:
	@$(MAKE) -C server help
$(TARGETS):
	@$(MAKE) -C server $@

# UI 测试可再生产物：旧 run / 旧多份后端缓存 / 测试数据根 / CEF 克隆与 TMPDIR 残留。
# 默认保留共享 SourcePackages/CEF 缓存与 daemon locks。
# 先看会删什么：client/xHelper/scripts/uitest/clean.sh --dry-run
uitest-clean:
	client/xHelper/scripts/uitest/clean.sh
