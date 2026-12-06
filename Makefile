# 根目录转发到 server/Makefile；所有目标在 server/ 下执行，.env 与相对路径不变
TARGETS := dev embed-frontend check-env build clean ci ci-frontend cover hooks \
           build-linux build-frontend deploy deploy-backend deploy-frontend \
           logs db-pull db-import restart

.PHONY: help $(TARGETS)
help:
	@$(MAKE) -C server help
$(TARGETS):
	@$(MAKE) -C server $@
