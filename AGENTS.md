# 项目约定

## Git 提交信息

- 遵循 Conventional Commits 规范，格式为 `<type>(<scope>): <中文摘要>`，`scope` 可省略；`type` 用 `feat`、`fix`、`docs`、`refactor`、`test`、`chore` 等。
- 标题和正文都用中文；代码标识、命令、专有名词保留原文。
- 每个 commit 都必须有标题和正文，标题与正文之间空一行。
- 正文用短 bullet points（`- ` 开头），概括这一批改了什么、为什么改；不要照抄标题，也别写成汇报腔或宣传稿。
- 提交信息里不要使用 emoji。
- 一个 commit 只做一件事；提交前跑 `go test ./...`、`go vet ./...`、`gofmt -l .`。

示例：

```text
feat: 增加抓包工具并处理 HTTP 401 重登

- 新增 capture_start、capture_status、capture_stop、capture_download 四个工具
- 抓包开始请求使用独立会话，避免阻塞状态查询
- 客户端遇到 HTTP 401 时重新登录并重试一次
```
