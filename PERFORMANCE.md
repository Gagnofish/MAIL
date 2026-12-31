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
