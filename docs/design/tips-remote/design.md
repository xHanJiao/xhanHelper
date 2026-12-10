# 小贴士改服务端下发

## 要解决什么

启动小贴士（当前 6 条）与帮助 →「小贴士」页共用一份写死在客户端的文案（`Shared/Views/LaunchTips.swift`）。
改一个错别字、加一条提示都要发客户端版本、等审核/装包。改成服务端下发，客户端只负责渲染。

轮播截图（`help-tour-*`）不在本次范围：那是图片资产，继续跟客户端走。

## 数据结构

`GET /api/tips`（Bearer 认证）返回：

```json
{
  "status": "ok",
  "data": {
    "version": 1,
    "groups": [
      { "id": "voice", "title": "语音" }
    ],
    "tips": [
      {
        "id": "voice.both-command",
        "group": "voice",
        "icon": "waveform",
        "title": "随时语音",
        "detail": "按住左右 Command 键，在悬浮条出现后说话，松开按键后发送；即使在后台也可以使用。",
        "keys": ["⌘", "⌘"]
      }
    ]
  }
}
```

| 字段 | 说明 |
|---|---|
| `version` | 目录版本，递增；客户端整份缓存，只用来排查新旧。 |
| `groups[].id/title` | 分组 id 与展示标题。顺序=数组顺序，不另设 order。 |
| `tips[].id` | **稳定字符串 slug**，`域.动作` 点分小写。落 `shown` 集合，**永不复用**；重排/插入不会让老条目重弹（旧实现是 Int 下标）。 |
| `tips[].group` | 指向 `groups[].id`。 |
| `tips[].icon` | SF Symbol 名。客户端渲染前判可用性，不可用回退 `lightbulb`（旧系统缺符号/拼错时不留空白）。 |
| `tips[].title/detail` | 标题 / 说明，服务端限长。 |
| `tips[].keys` | 键帽显示 token（`["⇧","⌘","M"]`），客户端不解析；`[]` = 无键帽。**不是**标准快捷键串——「双 ⌘ 同时按住」「按住空格」用 `cmd+shift+m` 表达不了。 |

服务端拒绝：空分组/空条目、重复 id、未知 group、空 title/detail/icon、id 不合 slug 规范、
title > 30 字、detail > 120 字、keys > 4 个或单个 > 6 字。校验在包初始化时跑，坏数据直接 panic（炸在启动）。

## 服务端

- 目录：`server/internal/tips/`，`tips.json` 与 Go 文件同包（`go:embed` 不能引用父目录）。
- `tips.Bundled()` 返回启动时解析并校验过的目录；路由只做 `view.JSONOK`。
- 改文案 = 改 JSON → 重新编译 → 重新部署后端。不做 DB 表、不做管理页、不做热更新。
- `make ci` 的包测试覆盖：内置目录合法、各种坏数据被拒。

## 客户端

- 模型：`TipsCatalog` / `LaunchTipGroup` / `LaunchTip`，稳定字符串 id。
- `LaunchTipsStore.catalog`：启动时先读 UserDefaults 缓存（`LocalPaths.scoped("xhan_launch_tips_catalog")`），
  没有/解析失败/不合法则用内置 `TipsCatalog.bundled`（当前 6 条，仅离线兜底，不要求跟服务端同步）。
- 启动时序：`runLaunchSequence` 里先起一个后台请求拉 `/api/tips`，**不阻塞**本次弹卡；
  `applyRemote` 校验通过后替换 `catalog` 并写缓存，本次/下次启动生效；失败只记日志，继续用缓存。
- `shown` 集合从 `Set<Int>` 改为 `Set<String>`（tip id）。
- 帮助页分组、标题、条目全部来自 `catalog`；两列布局判据从 `group == .content` 改为
  「该组所有条目 `keys.isEmpty`」，服务端加带键帽的条目不会排歪。
- 测试桥 `launch_tips` 增加 `tip_id`，`shown` 改字符串数组；`deep_05` 用它判 7 连弹不重复。

## 失败与降级

- 网络失败 / 401 / 非 200：`LogBuffer` 记一条，继续用缓存或内置目录，不影响启动。
- 服务端返回不合法目录：客户端 `isValid` 拦住，不替换、不写缓存。
- 内置目录只保证「有东西可展示」，不是权威副本。

## 不做

- tips 的图片/富文本、`min_app_version`、`enabled` 单条开关、`expires_at`、多语言。
- 设置页「快捷键指南」（`ShortcutGuideView`）仍写死；它是另一份清单，本次不动。
- 轮播截图服务端下发。

## AGENTS.md 影响

- 新增 `server/internal/tips/` 包、新增 `GET /api/tips` 接口：release 收口时更新目录树与 API 表。
