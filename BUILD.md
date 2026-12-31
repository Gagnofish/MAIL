# 从源码构建 MAIL

使用 Go 1.26.12。源码中不含私钥、账户或用户邮件。项目依赖版本见 go.mod 和 go.sum，第三方许可见 NOTICES.txt。下列命令在项目目录中的 Windows PowerShell 运行。

```powershell
go mod download
go mod verify
go test ./...
go vet ./...
go run github.com/tc-hib/go-winres@v0.3.3 simply --icon edge/icon256.png --arch amd64,arm64 --manifest gui --product-name MAIL --file-description MAIL --original-filename MAIL.exe --file-version 1.5.0 --product-version 1.5.0
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'
$env:GOARCH = 'amd64'
go build -buildvcs=false -trimpath -ldflags="-s -w -H=windowsgui" -o MAIL.exe .
```

ARM64 设备将 GOARCH 设置为 arm64。go-winres 只用于生成信封图标和 Windows 资源。跳过这一步也可以构建，图标和程序清单会不同。便携模式只需生成的 MAIL.exe。收藏夹模式需要将“设置收藏夹.cmd”与 MAIL.exe 放在同一目录，运行该脚本即可执行 `MAIL.exe --setup-favorites`。安装使用编译时嵌入的 edge 目录，包括 manifest.json 和 open.js。请保持 manifest.json 中的公钥与 transport.go 中允许的扩展来源一致。Edge-AddOn 目录下的脚本仍可用于旧版手动注册和注销。

GitHub 发布包使用上方命令构建，不附带 PublicImages.json。要复现 Windows 下载包，请将生成的 MAIL.exe、设置收藏夹.cmd、NOTICES.txt、使用说明和 Edge-AddOn 目录放入 MAIL 文件夹，再将 edge 目录整体复制到 MAIL/Edge-AddOn/edge 下。请勿在发布包中加入 native-host.json 或任何本机配置。

性能对照、参考文档和复测命令见 PERFORMANCE.md。

## 检查入口

- main_windows.go 使用 Windows 凭据管理器，负责打开 Edge 及可选本机消息注册。程序没有开机自启逻辑。
- favorites.go 安装本机程序、嵌入的扩展和本机消息清单。固定目录位于当前用户的本地应用数据目录。扩展使用 Edge 的 nativeMessaging 权限来启动程序，不写入收藏夹和 Edge 配置文件。
- app.go 限定浏览器可调用的操作，负责认证和会话变更。transport.go 处理回环接口、请求来源和扩展消息。edge/ 下是全部页面资源。
- mail.go 和 folders.go 负责 IMAP。reading.go 处理只读预取、当前文件夹的内存缓存与已读确认。prepared.go 负责预先解析正文和每次打开时刷新图片访问标识，sections.go 处理 IMAP 分段读取。parse.go 提取 MIME 正文和附件。render.go 过滤图文内容，pictures.go 负责受限的 HTTPS 图片获取。image_proxy.go 和 image_proxy_windows.go 处理代理选择，cached_images.go 负责短时内存缓存，public_images.go 负责只读缓存的验证和过期检查。send.go 通过 STARTTLS 发信，SMTP 确认后单独保存副本。
- 测试只连接内存管道和本机测试服务。没有真实凭据，不向外部发送邮件。Linux 下可以运行测试和交叉编译，Windows 凭据读写和 Edge 扩展安装需在 Windows 中另行验证。
