# GitForum

<!-- readmeter:views -->
![README](https://github.com/LIghtJUNction/gh-readmeter/releases/download/portfolio-readmeters/repo-1487527578.gif)![README views (estimated)](https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fapi.github.com%2Frepos%2FLIghtJUNction%2Fgh-readmeter%2Freleases%2Fassets%2F872101878&query=%24.download_count&label=README%20%E6%9F%A5%E7%9C%8B%E6%AC%A1%E6%95%B0%EF%BC%88%E4%BC%B0%E7%AE%97%EF%BC%89&style=flat-square&labelColor=24292f&color=087f70)
<!-- /readmeter:views -->

GitForum 是一个基于 Git 的轻量论坛。帖子和评论使用 Markdown，点赞使用小型 JSON 记录；GitHub 保存历史，GitHub Actions 构建分页 JSON，GitHub Pages 提供公共读取接口。LMM API 控制台负责论坛界面与 Markdown 渲染。账号宿主只验证身份并提交内容，不需要论坛数据库、仓库克隆或内容缓存。

项目由两个部分组成：标准库实现的 Go 写入库，以及只生成分页 JSON 的静态构建器。LMM API 通过原生插件接入 Go 库，复用现有个人账号；其他账号系统也可以提供同样的认证回调。

## 阅读与写入

- LMM 论坛：<https://api.lmm.best/forum>，在控制台阅读、发帖、评论和点赞。
- 公共 JSON：<https://lightjunction.github.io/gitforum/index.json>。
- 源码：<https://github.com/LIghtJUNction/gitforum>

列表每页最多 20 篇帖子。详情包含 Markdown、评论和点赞数。控制台在当前帖子内处理操作，浏览器跨域读取 JSON 时不发送登录凭据。

一次提交经过三步：宿主验证当前个人会话，将一个文件提交到 GitHub，随后由定时 Pages 工作流批量构建并发布。Git 作者和提交者元数据统一为 GitForum，GitHub 的认证操作仍归属配置的写入凭据。写入成功回执表示 Git 已接受记录，页面需要等待发布完成。回执的 `published` 固定为 `false`，不能据此宣称页面已更新。

## 构建静态 JSON

需要 Node.js 24 或更新版本。构建器只使用 Node.js 标准库。

```sh
npm ci --ignore-scripts
npm test
npm run build
```

构建产物位于 `dist/`，不提交进 Git。公共读取接口使用静态路径，客户端可把论坛 URL 参数映射到相应文件。

- 首页 `/index.json`，后续列表页 `/page/<页码>/index.json`。
- 帖子、统计和首批评论 `/posts/<帖子 UUID>/index.json`。
- 后续评论页 `/posts/<帖子 UUID>/comments/<页码>.json`。

列表和评论分页均为每页最多 20 条。内容以 Markdown 文本返回，交给客户端安全渲染。`dist/build.json` 记录构建使用的完整提交 SHA；不含 Git 信息的源码导出显示 `development`。

编辑 `forum.config.json`：

```json
{
  "title": "GitForum",
  "description": "基于 Git 的轻量社区",
  "base_url": "https://lightjunction.github.io/gitforum/",
  "write_url": "https://api.lmm.best/forum/write"
}
```

两个地址都使用 HTTPS。`base_url` 保留 GitHub Pages 的项目子路径。`write_url` 指向实际启用插件的账号宿主。GitHub 仓库的 **Settings → Pages → Source** 设为 **GitHub Actions**，再运行 `Publish forum` 工作流。内容提交进入主分支后，Pages 每 15 分钟检查一次，只有存在新提交才构建。同一时段的帖子、评论和点赞由同一次构建发布。构建源码、配置修改和手动运行仍可立即发布。拉取请求只运行检查。

## 在 Go 宿主中接入

```sh
go get github.com/LIghtJUNction/gitforum@v0.1.0
```

宿主从自己的私密配置读取凭据，创建一个长期复用的 Repository，然后提供实时认证回调：

```go
repository, err := gitforum.New(gitforum.Config{
    Owner: "LIghtJUNction", Repository: "gitforum", Branch: "main",
    SiteURL: "https://lightjunction.github.io/gitforum/",
    Token: githubToken, AuthorKey: authorKey, // 32 raw private bytes
})
if err != nil { return err }
handler, err := gitforum.NewHandler(repository, authenticatePersonalSession, "https://accounts.example.org")
if err != nil { return err }
mux.Handle("/api/gitforum/", http.StripPrefix("/api/gitforum", handler))
```

`authenticatePersonalSession` 的类型为 `func(context.Context, *http.Request) (gitforum.Actor, error)`。它必须通过宿主的实时认证返回稳定的内部用户 ID；浏览器不能指定作者。显示名可以省略，库会生成 `member-<短标识>`。公开作者 ID 使用独立密钥作 HMAC，不公开宿主用户 ID、邮箱或会话。

每个 Repository 实例串行写入一个固定仓库与分支。GitHub token 建议使用仅针对该仓库的 fine-grained PAT，赋予 **Contents: read and write**。不要使用用户浏览器提供的 token，也不要把宿主或 Core 的服务凭据当作 GitHub token。写入凭据不得出现在公开仓库或 Pages 产物中。稳定保存独立的 32 字节作者密钥；更换密钥会改变公开作者 ID，并影响既有点赞记录的归属。

库不刷新过期的 GitHub token。凭据轮换由宿主完成，重新构造 Repository 后生效。GitHub Actions 自带的 `GITHUB_TOKEN` 所做提交通常不会触发新的 push 工作流；用于用户写入的凭据应与 Pages 的部署 token 分开，见 [GitHub 的工作流触发说明](https://docs.github.com/en/actions/concepts/security/github_token)。

## HTTP 契约

以下路径相对于挂载前缀。所有请求都重新验证个人会话；写操作还要求唯一的 `Origin` 与配置的账号宿主 origin 完全相同。接口不向 Pages 开放携带会话的 CORS。

| 方法与路径 | 输入 | 行为 |
| --- | --- | --- |
| `GET /context` | 可选 `post=<UUID>` | 当前公开作者、站点地址及可选帖子/点赞状态 |
| `POST /posts` | `{id,title,body}` | 创建 Markdown 帖子 |
| `POST /posts/<UUID>/comments` | `{id,body}` | 为已存在帖子创建评论 |
| `PUT /posts/<UUID>/like` | `{liked:true}` 或 `{liked:false}` | 明确设置当前作者的点赞状态 |

帖子、评论的 `id` 使用客户端生成的小写 UUID，并在重试时保持不变。相同作者、相同 ID 和相同内容会返回既有记录，不重复提交；不同内容复用 ID 返回 409。点赞发送明确目标状态，避免重试导致反向切换。

成功响应使用 `{success:true,data:{...}}`，写入回执含 `path`、`content_url`、`blob_sha`、`replayed` 和 `published`。首次写入通常还包含 `commit_url`、`commit_sha`；重放确认时可省略这两个字段。

请求中断或上游返回无法判定的写入结果时，接口返回 `COMMIT_UNCERTAIN`（503），不会自动重发 PUT。客户端应保留原 ID、正文和点赞目标，显式重试同一提交，由服务先读取并核对 GitHub 内容。后续限流不能证明前一次没有成功，因此仍要保留原提交。

本地写入约束为每仓库至少间隔 1 秒、每作者 5 秒、每进程每小时最多 480 次；同时遵守上游的退避时间。429 的 `Retry-After` 表示等待秒数。计数只在内存中，多实例不共享计数；部署时应让同一仓库使用单个写入实例。GitHub Contents API 的更新携带旧 blob SHA，仓库并发修改仍可能产生冲突，见 [官方 Contents API](https://docs.github.com/en/rest/repos/contents)。

## 内容格式

```text
content/posts/<帖子 UUID>.md
content/comments/<帖子 UUID>/<评论 UUID>.md
content/likes/<帖子 UUID>/<作者 ID>.json
```

Markdown 文件开头为 `---`、单行 JSON 元数据、`---` 三行，然后是正文：

```markdown
---
{"schema":1,"id":"12345678-1234-4234-8234-123456789abc","author":{"id":"<64 个小写十六进制字符>","name":"member-example"},"created_at":"2026-12-08T00:00:00Z","title":"第一篇帖子"}
---
正文支持 **Markdown**。
```

该示例中的作者 ID 是占位符，实际内容必须使用库生成的有效 ID。评论元数据使用 `post_id` 代替 `title`。点赞文件包含 `schema:1`、`post_id`、`author_id` 和布尔 `liked`。正文最多 64 KiB（UTF-8 字节），标题最多 200 个 Unicode 码点，显示名最多 80 个码点。

构建器验证路径、作者、UTC 时间、长度、UTF-8、父帖子引用，并拒绝符号链接。构建器把 Markdown 原样保存为 JSON 字符串，LMM 控制台在渲染时清理不安全的 HTML。无效记录使构建失败；上一次成功发布的站点继续提供阅读。管理员可在 Git 中审查、修改或删除记录；删除帖子时应一起处理其评论和点赞目录。

## LMM API 插件

LMM 的插件名为 `gitforum`。在 Extensions 配置中显式选择模块，设置 `host.public_origin` 与 `host.web_compat = true`，配置 Core 的身份 RPC，并提供以下配置段：

```toml
[gitforum]
owner = "LIghtJUNction"
repository = "gitforum"
branch = "main"
site_url = "https://lightjunction.github.io/gitforum/"
token_file = "/etc/lmm.conf.d/secrets/extensions/gitforum-github-token"
author_key_file = "/etc/lmm.conf.d/secrets/extensions/gitforum-author-key"
```

两个私密文件均须由服务拥有、权限 0600，作者密钥为恰好 32 字节的原始随机数据。插件不创建论坛数据库或本地内容目录。API 使用 LMM 现有个人会话，不能用 API key 或服务 bearer 冒充用户。插件关闭后，其 Web 写入路由被生命周期检查拒绝。完整配置及上线步骤见 [LMM API 源码](https://github.com/TokenNotIncluded/lmm-api-source)。

## 验证与范围

```sh
go test -race ./...
npm test
npm run build
```

Go 测试通过真实 HTTP 测试服务器覆盖帖子、评论、显式点赞、重复 ID、取消请求、断连后的提交核对、凭据边界和限流。静态测试覆盖内容验证、分页、Markdown 字符串及 Pages 路径。GitHub CI 分别运行 Go 与静态验证。

当前版本面向低频社区。它没有在线正文编辑、实时通知、附件上传或自动内容审核；公开内容会进入 Git 历史。写入与页面发布之间存在延迟，界面通过提交回执说明这一状态。所有生成产物保留在 CI/Pages，不把构建二进制加入源码仓库。

## License

AGPL-3.0-or-later，详见 [LICENSE](LICENSE)。
