# MAIL 1.11 翻页和打开邮件

使用同一台 Linux 测试机和 95 封合成邮件，每次模拟 IMAP 往返等待 120 毫秒，传输速率为 4 MiB/s。下表为各版本运行 5 次的中位数，单位为毫秒。计时从本机程序收到请求开始，到返回列表或已解析正文为止。包含序列化，不包含浏览器绘制、外部图片、连接和登录时间。

| 操作 | 1.10.2 | 1.11.0 |
| --- | ---: | ---: |
| 首次获取列表 | 248.08 | 245.10 |
| 在某封邮件悬停后打开相邻一封 | 141.88 | 0.87 |
| 切换到下一页 | 245.79 | 0.20 |
| 立即打开下一页的第一封 | 219.91 | 0.88 |
| 返回上一页 | 245.72 | 0.74 |
| 重新打开上一页读过的邮件 | 356.85 | 1.12 |

这里测量的是**预取完成后**的等待时间。测试在各步骤间留出了约 400 至 500 毫秒供后台准备。新版用空闲时间提前取回数据，增加了一部分网络流量。第一次打开、快速连续翻页、搜索、缓存过期、大邮件、服务器响应较慢时，仍可能等待网络。未经真实 iCloud 账户测速。

- 参考 [Mailspring 的正文缓存](https://github.com/Foundry376/Mailspring/blob/0c27be2da5cba18e03b258ac399b6a049c0face4/app/src/flux/stores/message-store.ts#L322-L346)和[列表快捷操作](https://github.com/Foundry376/Mailspring/blob/0c27be2da5cba18e03b258ac399b6a049c0face4/app/internal_packages/thread-list/lib/thread-list-quick-actions.tsx)，复用已读过的正文，并允许不打开邮件直接操作。
- 参考 [Proton Mail 的列表预加载](https://github.com/ProtonMail/WebClients/blob/eda401b23cb2edbc4721c9bff401e7960bb36a5b/applications/mail/src/app/hooks/mailbox/usePreLoadElements.ts#L23-L70)和[阅读位置预取](https://github.com/ProtonMail/WebClients/blob/eda401b23cb2edbc4721c9bff401e7960bb36a5b/applications/mail/src/app/hooks/conversation/useCategoryViewConversationPrefetch.ts)，优先获取可能马上要读的邮件，跳过已缓存内容。
- MAIL 用自己的 Go IMAP 逻辑实现。缓存只留在本机进程内，按连接、文件夹和 UIDVALIDITY 隔离。普通列表最多保留 3 页、每页 30 封、有效期 60 秒。移动或删除后作废旧分页。预取正文使用 BODY.PEEK，外部图片只在实际阅读时请求。

复测时，在两个独立的源码目录中使用 1.11.0 的 comparison_test.go。旧版设置 MAIL_BASELINE=1 跳过尚未支持的下一页提示。

```sh
# v1.10.2
MAIL_PAGES=1 MAIL_BASELINE=1 go test -tags measure -run '^TestCompare$' -v -count=5 .
# v1.11.0
MAIL_PAGES=1 go test -tags measure -run '^TestCompare$' -v -count=5 .
```

# MAIL 1.10 转发附件测试

在同一台 Linux 测试机上，用脚本模拟 Edge 的本机消息协议，转发一个 14,000,000 字节的合成文件。两个版本各运行 3 次。每次都在模拟发送端逐字节核对附件。

| 准备转发附件 | 1.9.0 | 1.10.0 |
| --- | ---: | ---: |
| 本机消息请求次数 | 72 | 36 |
| 双向通信量（含消息头） | 37,351,736 字节 | 15,124 字节 |
| 准备耗时中位数 | 940 毫秒 | 63 毫秒 |

1.9 需要分块下载到浏览器，再分块交回本机程序。1.10 直接把解码后的数据写入本机发送缓冲区，浏览器只接收文件信息和进度。计时从请求第一块数据开始，到附件准备完毕为止。数据源在内存中，未计入实际 iCloud 收发、页面绘制或最终邮件编码。实际耗时受电脑和网络影响。

# MAIL 1.9 打开速度对照

在同一台 Linux 测试机上，使用 1.9 的 comparison_test.go 分别测试 1.8.0 和 1.9.0。每版运行 5 次，下表为中位数。模拟 IMAP 服务器每次往返 120 毫秒，传输速度 4 MiB/s，按客户端请求提供邮件结构。测试数据为虚构邮件。

| 本机程序操作 | 1.8.0 | 1.9.0 |
| --- | ---: | ---: |
| 登录后读取收件箱列表 | 243.35 毫秒 | 243.43 毫秒 |
| 悬停预读后打开 | 1.01 毫秒 | 0.60 毫秒 |
| 直接打开未预读的小邮件 | 145.01 毫秒 | 149.04 毫秒 |
| 打开带 3 MiB PDF 附件的邮件 | 267.40 毫秒 | 147.87 毫秒 |

带附件的测试信少了一次查询邮件结构的网络往返。普通邮件和列表变化较小。悬停预读后的单次结果在 0.31 到 11.05 毫秒之间，有波动。计时从本机程序收到请求开始，到正文或列表数据可返回为止，不包含启动、登录、浏览器绘制、外部图片加载或附件下载。真实邮箱速度还取决于网络和邮件结构。

复测时将 1.9 的 comparison_test.go 复制到 1.8 源码的临时副本，分别在两个版本的目录中运行以下命令。

```powershell
go test -tags measure -run '^TestCompare$' -count=5 -timeout 90s -v .
```

另有 TestOpenBeforePrefetchCompletes 模拟服务器暂缓交付另一封邮件的情况。测试检查已返回的正文能否立即打开，同时确认只有打开的邮件会标为已读。

# MAIL 1.4 打开速度测试

这次优化主要针对连续切换邮件和带文件附件的邮件。对一封未预读的小邮件，MAIL 仍要先从 iCloud 获取正文。

## 本地对照结果

同一台 Linux 测试机上分别运行 MAIL 1.3 和 1.4 的本机邮件程序。测试使用模拟 IMAP 服务器、虚构账号和合成邮件，未访问真实邮箱。每条命令模拟 120 毫秒的网络往返，传输速度设为 4 MiB/s。每组运行 5 次，表中为中位数，四舍五入至毫秒。

| 操作 | 1.3 | 1.4 |
| --- | ---: | ---: |
| 已登录后读取收件箱列表 | 379 毫秒 | 253 毫秒 |
| 打开已预读的第一封 | 16 毫秒 | 2 毫秒 |
| 立即切到另一封已预读邮件 | 134 毫秒 | 2 毫秒 |
| 再次打开刚读过的邮件 | 14 毫秒 | 1 毫秒 |
| 先悬停再打开列表中较靠下的邮件 | 172 毫秒 | 2 毫秒 |
| 直接打开尚未预读的普通邮件 | 184 毫秒 | 168 毫秒 |
| 打开带 3 MiB 模拟 PDF 附件的邮件 | 1215 毫秒 | 278 毫秒 |

计时从本机程序收到请求开始，到生成可交给 Edge 的响应结束。未计入启动程序、登录、鼠标停留、预读、浏览器排版绘制、外部图片下载以及后台已读确认时间。因此，表中的 2 毫秒只代表正文返回时间。真实体验取决于网络、电脑、服务端响应以及邮件结构。

测试邮箱有 9 封邮件，使用同样的约 62 KB HTML 正文。带附件的测试信有一个标记为 PDF 的合成文件，编码后约 4 MiB。先加载列表，等待 450 毫秒后连续读取两封，第二封在第一封的已读回复到达前点开。悬停场景在 1.4 发送预读提示后等待 320 毫秒再计时，1.3 空等相同时长。单独的浏览器测试验证了停留约 140 毫秒后发出提示。没有预读时，小邮件仍需一次往返。无法拆分的大邮件可能因多一次结构查询而更慢。

## 依据与具体取舍

- [iCloud 网页版阅读邮件](https://support.apple.com/zh-cn/guide/icloud/mm6b1a0b80/icloud)和[下载附件](https://support.apple.com/zh-cn/guide/icloud/mm6b1a4d4d/icloud)分别说明了选信阅读和点选文件下载的操作。Apple 未在这两篇文档中说明网页端如何预取。MAIL 使用 [IMAP FETCH](https://www.rfc-editor.org/rfc/rfc9051.html#section-6.4.5) 查询邮件结构，优先传输文字和正文所需的内嵌图片，能分离的文件留到下载或转发时再取。
- [Outlook 缓存 Exchange 模式](https://support.microsoft.com/en-us/outlook/turn-on-cached-exchange-mode)会使用本地副本并与服务器同步。MAIL 只在本次连接的内存中复用近期内容，没有离线邮箱数据库。
- [Gmail 客户端同步指南](https://developers.google.com/workspace/gmail/api/guides/sync)建议缓存近期邮件，并用轻量请求同步变动。[Gmail 附件接口](https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.messages.attachments)也支持单独获取附件。MAIL 复用已解析的正文，当同一文件夹、页码和邮件编号范围稳定时，刷新只重新取回编号与标记。若编号对不上，就重新加载这页的发件人、主题和时间。
- [Apple 邮件隐私保护](https://www.apple.com/legal/privacy/data/en/mail-privacy-protection/)可以通过中继在后台获取远程内容。MAIL 没有 Apple 的隐私中继，因此预读不会联系图片服务器。只有实际打开后才按原设置自动加载外部图片。

## 复测

源码包内的 comparison_test.go 只在启用 measure 构建标签时运行。在 Windows PowerShell 中进入 1.4 源码目录，按 BUILD.md 准备 Go 依赖，执行以下命令。

```powershell
go test -tags measure -run '^TestCompare$' -count=5 -timeout 90s -v .
```

复测 1.3 时，把同一个 comparison_test.go 复制到 1.3 源码目录，进入该目录后执行以下命令。环境变量仅用于关闭旧版不支持的悬停提示。

```powershell
$env:MAIL13_BASELINE = '1'
go test -tags measure -run '^TestCompare$' -count=5 -timeout 90s -v .
Remove-Item Env:MAIL13_BASELINE
```

每行 METRIC 的数值单位是毫秒。list、ready、rapid、again、hover、cold、large 依次对应表格的七行。测试只监听临时回环端口，使用模拟凭据。
