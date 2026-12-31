package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

func setupFavorite() error {
	base, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	manifest := filepath.Join(base, favoritesFolder, nativeName)
	k, err := registry.OpenKey(registry.CURRENT_USER, regPath, registry.QUERY_VALUE)
	upgrade := false
	if err == nil {
		registered, _, _ := k.GetStringValue("")
		k.Close()
		upgrade = strings.EqualFold(registered, manifest)
	}
	file, err := installFavoriteFiles(base, exe)
	if err != nil {
		return err
	}
	if err = registerManifest(file); err != nil {
		return err
	}
	// Edge requires the user to approve an unpacked extension in its own UI.
	_ = openEdge("edge://extensions/")
	if upgrade {
		alert("已更新本机程序和扩展，当前版本为 " + mailVersion + "。\n\n请在 edge://extensions 找到 MAIL，点一次“重新加载”，然后打开原来的收藏。登录信息已保留。\n\n如果尚未加载扩展，请选择“加载解压缩的扩展”，选中 " + filepath.Join(filepath.Dir(file), "extension") + "。")
		return nil
	}
	alert("已为当前 Windows 用户准备好 MAIL。请在常用的 Edge 配置文件中完成一次设置。\n\n1. 在 edge://extensions 打开“开发人员模式”，点击“加载解压缩的扩展”。若有旧版 MAIL，请先移除旧扩展。\n\n2. 选择这个文件夹，或在选择窗口中输入下方路径。\n\n" + filepath.Join(filepath.Dir(file), "extension") + "\n\n3. 等 MAIL 自动打开，按 Ctrl+D 保存到收藏夹。以后点击该收藏即可。")
	return nil
}

func main() {
	a := &app{vault: windowsVault{}, connect: connect}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--setup-favorites":
			if err := setupFavorite(); err != nil {
				alert("无法完成设置。请关闭所有 MAIL 标签页，将压缩包完整解压后重试，并确认当前用户可写入本地应用数据目录。")
			}
		case "--install-edge", "--remove-edge":
			remove := os.Args[1] == "--remove-edge"
			if err := register(remove); err != nil {
				alert("操作失败。请确认已完整解压到自己的可写文件夹，且 Edge 策略允许本机消息。")
			} else if remove {
				alert("已注销 Edge 本机消息入口。请在 edge://extensions 中移除 MAIL。已记住的凭据需在 MAIL 中单独移除。")
			} else {
				alert("已注册当前用户的本机消息入口。请在 Edge 打开 edge://extensions，启用开发人员模式，点“加载解压缩的扩展”，选中 Edge-AddOn 下的 edge 文件夹。")
			}
		case extensionOrigin:
			a.updates = favoriteUpdater()
			native(a, os.Stdin, os.Stdout)
		}
		return
	}
	if err := portable(a, openEdge); err != nil {
		alert("无法打开本机邮箱。请确认已安装 Microsoft Edge，并允许本机回环连接。")
	}
}
