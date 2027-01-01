package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/danieljoos/wincred"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const target = "MAIL/iCloud/IMAP"

type windowsVault struct{}

func (windowsVault) load() (credential, error) {
	c, err := wincred.GetGenericCredential(target)
	if errors.Is(err, wincred.ErrElementNotFound) {
		return credential{}, nil
	}
	if err != nil {
		return credential{}, err
	}
	defer clear(c.CredentialBlob)
	return credential{c.UserName, string(c.CredentialBlob), c.LastWritten.UnixNano()}, nil
}

func (windowsVault) save(c credential) error {
	g := wincred.NewGenericCredential(target)
	g.Persist = wincred.PersistLocalMachine
	g.UserName = c.email
	g.Comment = "MAIL App 专用密码"
	g.CredentialBlob = []byte(c.password)
	defer clear(g.CredentialBlob)
	return g.Write()
}

func (windowsVault) forget() error {
	err := wincred.NewGenericCredential(target).Delete()
	if errors.Is(err, wincred.ErrElementNotFound) {
		return nil
	}
	return err
}

func wide(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

func alert(message string) {
	windows.MessageBox(0, wide(message), wide("MAIL"), windows.MB_OK|windows.MB_SETFOREGROUND)
}

func openEdge(url string) error {
	for _, base := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		dir := os.Getenv(base)
		if !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, "Microsoft", "Edge", "Application", "msedge.exe")
		if _, err := os.Stat(path); err == nil {
			cmd := exec.Command(path, "--new-tab", url)
			if err := cmd.Start(); err == nil {
				return cmd.Process.Release()
			}
		}
	}
	return errors.New("Edge unavailable")
}

// Optional registration is local to the Windows user. Normal startup never
// touches the Edge registry or changes browser security settings.
const regPath = `Software\Microsoft\Edge\NativeMessagingHosts\` + hostName

func register(remove bool) error {
	if remove {
		err := registry.DeleteKey(registry.CURRENT_USER, regPath)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	manifest, err := nativeManifest(path)
	if err != nil {
		return err
	}
	file := filepath.Join(filepath.Dir(path), "native-host.json")
	if err := os.WriteFile(file, manifest, 0600); err != nil {
		return err
	}
	return registerManifest(file)
}

func registerManifest(file string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, regPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue("", file)
}

// Use the themed Windows dialog when common controls v6 are available.
func setupNotice(title, body string) {
	dialog := windows.NewLazySystemDLL("comctl32.dll").NewProc("TaskDialog")
	if dialog.Find() == nil {
		const closeButton = 0x20
		result, _, _ := dialog.Call(0, 0,
			uintptr(unsafe.Pointer(wide("MAIL"))), uintptr(unsafe.Pointer(wide(title))),
			uintptr(unsafe.Pointer(wide(body))), closeButton, 0, 0)
		if result == 0 {
			return
		}
	}
	alert(title + "\n\n" + body)
}

func setupFavorite() error {
	base, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir := filepath.Join(base, favoritesFolder)
	manifest := filepath.Join(dir, nativeName)
	registered := ""
	if k, err := registry.OpenKey(registry.CURRENT_USER, regPath, registry.QUERY_VALUE); err == nil {
		registered, _, _ = k.GetStringValue("")
		k.Close()
	}
	previous, _ := os.ReadFile(filepath.Join(dir, "extension", "manifest.json"))
	existing := strings.EqualFold(registered, manifest) && manifestVersion(previous) != ""
	file, err := installFavoriteFiles(base, exe)
	if err != nil {
		return err
	}
	if err = registerManifest(file); err != nil {
		return err
	}

	path := filepath.Join(dir, "extension")
	const settings = "edge://extensions/"
	if existing {
		// Do not overwrite the clipboard on upgrades or repair. Registration
		// is per Windows user, extension loading is per Edge profile.
		body := "打开原来的 MAIL 收藏即可。"
		if newer("1.10.1", manifestVersion(previous)) {
			_ = openEdge(settings)
			body = "请在 edge://extensions 找到 MAIL，点一次“重新加载”，再打开原收藏。请保留原收藏，无需收藏临时的 127.0.0.1 地址。"
		}
		setupNotice("MAIL "+mailVersion+" 已就绪", body+"无需移除扩展或重新收藏。\n\n如果当前 Edge 还没有 MAIL，请在 edge://extensions 开启“开发人员模式”，点“加载解压缩的扩展”，选择以下目录。\n\n"+path)
		return nil
	}

	copied := copyDirectory(path)
	opened := openEdge(settings) == nil
	title, body := firstSetupGuide(path, copied, opened)
	setupNotice(title, body)
	return nil
}

func windowsApp(u *updater) *app {
	p := &imapProfile{vault: windowsVault{}}
	if u != nil {
		p.dir = u.dir
	}
	return &app{vault: p, connect: p.connect, updates: u}
}

func main() {
	arg := ""
	if len(os.Args) > 1 {
		arg = os.Args[1]
	}
	switch arg {
	case "", "--setup-favorites":
		err := setupFavorite()
		if errors.Is(err, errOlderDownload) {
			setupNotice("已保留较新版本", "请从 Edge 收藏夹打开 MAIL。需要修复时请下载最新版本。")
		} else if err != nil {
			alert("无法完成设置。请关闭所有 MAIL 标签页，再双击下载的程序，并确认当前用户可写入本地应用数据目录。")
		}
	case "--install-edge", "--remove-edge":
		remove := arg == "--remove-edge"
		if err := register(remove); err != nil {
			alert("操作失败。请确认当前用户拥有目录写入权限，且 Edge 策略允许本机消息。")
		} else if remove {
			alert("已注销 Edge 本机消息入口。请在 edge://extensions 中移除 MAIL。已记住的凭据需在 MAIL 中单独移除。")
		} else {
			alert("已注册当前用户的本机消息入口。请在 Edge 打开 edge://extensions，启用开发人员模式，点“加载解压缩的扩展”，选中 Edge-AddOn 下的 edge 文件夹。")
		}
	case extensionOrigin:
		a := windowsApp(favoriteUpdater())
		native(a, os.Stdin, os.Stdout)
	case "--portable":
		a := windowsApp(nil)
		if err := portable(a, openEdge); err != nil {
			alert("无法打开本机邮箱。请确认已安装 Microsoft Edge，并允许本机回环连接。")
		}
	}
}
