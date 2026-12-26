// PC Remote: lets the owner of this PC control it from a web page.
package main

import (
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"fyne.io/systray"
	"github.com/pion/webrtc/v4"
	qrcode "github.com/skip2/go-qrcode"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// siteURL is the address of the web page; the GitHub build fills it in.
var siteURL = ""

//go:embed assets/idle.ico
var iconIdle []byte

//go:embed assets/active.ico
var iconActive []byte

//go:embed assets/off.ico
var iconOff []byte

//go:embed assets/code.html
var codePage string

type iceServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

type config struct {
	Code       string      `json:"code"`
	Brokers    []string    `json:"brokers"`
	ICEServers []iceServer `json:"ice_servers"`
	// Locked is parental mode: only an administrator may stop the program,
	// change the code or unlock it. The tray icon stays visible.
	Locked bool `json:"locked"`
}

func onThread(f func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return f()
}

type app struct {
	dir string
	cfg config

	mu      sync.Mutex
	sig     *signaler
	srv     *server
	enabled bool
	online  bool
	active  bool

	status *systray.MenuItem
	kick   *systray.MenuItem
}

func (a *app) load() error {
	a.cfg = config{
		Brokers: []string{"wss://broker.emqx.io:8084/mqtt", "wss://broker.hivemq.com:8884/mqtt", "wss://test.mosquitto.org:8081/mqtt"},
		ICEServers: []iceServer{{URLs: []string{
			"stun:stun.l.google.com:19302", "stun:stun.cloudflare.com:3478", "stun:stun.sipnet.ru:3478"}}},
	}
	b, err := os.ReadFile(filepath.Join(a.dir, "config.json"))
	if err == nil {
		if err := json.Unmarshal(b, &a.cfg); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	a.cfg.Code = normalizeCode(a.cfg.Code)
	if len(a.cfg.Code) == codeLen {
		return nil
	}
	a.cfg.Code = newCode()
	return a.save()
}

func (a *app) save() error {
	b, _ := json.MarshalIndent(a.cfg, "", "  ")
	return os.WriteFile(filepath.Join(a.dir, "config.json"), b, 0o600)
}

func (a *app) start() error {
	sec, err := deriveSecrets(a.cfg.Code)
	if err != nil {
		return err
	}
	var ice []webrtc.ICEServer
	for _, s := range a.cfg.ICEServers {
		ice = append(ice, webrtc.ICEServer{URLs: s.URLs, Username: s.Username, Credential: s.Credential})
	}
	srv := &server{ice: ice}
	srv.onActive = func(on bool) {
		a.mu.Lock()
		if a.srv == srv {
			a.active = on
		}
		a.mu.Unlock()
		a.show()
	}
	a.mu.Lock()
	a.srv, a.enabled = srv, true
	a.mu.Unlock()
	sig := startSignaler(sec, a.cfg.Brokers, srv.offer, func(on bool) {
		a.mu.Lock()
		if a.srv == srv {
			a.online = on
		}
		a.mu.Unlock()
		a.show()
	})
	a.mu.Lock()
	a.sig = sig
	a.mu.Unlock()
	a.show()
	return nil
}

func (a *app) stop() {
	a.mu.Lock()
	sig, srv := a.sig, a.srv
	a.sig, a.srv = nil, nil
	a.enabled, a.online, a.active = false, false, false
	a.mu.Unlock()
	if sig != nil {
		sig.stop()
	}
	if srv != nil {
		srv.shutdown()
	}
	a.show()
}

func (a *app) show() {
	a.mu.Lock()
	defer a.mu.Unlock()
	text, icon := "Подключение к сети…", iconOff
	switch {
	case !a.enabled:
		text = "Доступ выключен"
	case a.active:
		text, icon = "Компьютером управляют удалённо", iconActive
	case a.online:
		text, icon = "Готов к подключению", iconIdle
	}
	systray.SetIcon(icon)
	systray.SetTooltip("PC Remote: " + text)
	a.status.SetTitle(text)
	if a.active {
		a.kick.Enable()
	} else {
		a.kick.Disable()
	}
}

// showCode opens a local page with the access code. It lies next to the
// config, which holds the same code.
func (a *app) showCode() {
	link, qr := "", template.URL("")
	if siteURL != "" {
		link = siteURL + "#" + a.cfg.Code
		if png, err := qrcode.Encode(link, qrcode.Medium, 440); err == nil {
			qr = template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
		}
	}
	name, _ := os.Hostname()
	path := filepath.Join(a.dir, "code.html")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err == nil {
		err = template.Must(template.New("").Parse(codePage)).Execute(f, map[string]any{
			"Code": prettyCode(a.cfg.Code), "Link": link, "QR": qr, "Name": name, "Site": siteURL})
		f.Close()
	}
	if err == nil {
		err = shellOpen("open", path, "")
	}
	if err != nil {
		log.Printf("code page: %v", err)
		message("Код доступа: " + prettyCode(a.cfg.Code))
	}
}

func shellOpen(verb, file, args string) error {
	v, _ := windows.UTF16PtrFromString(verb)
	f, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return err
	}
	p, _ := windows.UTF16PtrFromString(args)
	return windows.ShellExecute(0, v, f, p, nil, windows.SW_SHOWNORMAL)
}

func ask(text string) bool {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString("PC Remote")
	r, _ := windows.MessageBox(0, t, c, windows.MB_YESNO|windows.MB_ICONQUESTION|windows.MB_SETFOREGROUND)
	return r == 6
}

func message(text string) {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString("PC Remote")
	windows.MessageBox(0, t, c, windows.MB_OK|windows.MB_ICONINFORMATION|windows.MB_SETFOREGROUND)
}

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

// installedExe is a stable copy of the program inside the config folder.
// Autostart points here, so it keeps working even if the downloaded file is
// moved, renamed or cleaned out of Downloads.
func (a *app) installedExe() string { return filepath.Join(a.dir, "PCRemote.exe") }

// installSelf copies the running program to the stable path and returns it.
func (a *app) installSelf() (string, error) {
	target := a.installedExe()
	exe, err := os.Executable()
	if err != nil {
		return target, err
	}
	if strings.EqualFold(exe, target) {
		return target, nil // already running from the stable copy
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		return target, err
	}
	tmp := target + ".new"
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return target, err
	}
	if err := os.Rename(tmp, target); err != nil {
		os.Remove(tmp)
		return target, err
	}
	return target, nil
}

func autostartCommand(exe string) string { return `"` + exe + `" -quiet` }

func (a *app) autostart() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetStringValue("PCRemote")
	return err == nil && strings.EqualFold(v, autostartCommand(a.installedExe()))
}

func (a *app) setAutostart(on bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		return k.DeleteValue("PCRemote")
	}
	exe, err := a.installSelf()
	if err != nil {
		return err
	}
	return k.SetStringValue("PCRemote", autostartCommand(exe))
}

// refreshInstall keeps the stable copy up to date when a newer build is run
// from elsewhere, so autostart launches the current version after a reboot.
func (a *app) refreshInstall() {
	if !a.autostart() {
		return
	}
	if exe, err := os.Executable(); err == nil && !strings.EqualFold(exe, a.installedExe()) {
		if _, err := a.installSelf(); err != nil {
			log.Printf("refresh install: %v", err)
		}
	}
}

func elevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}

// Parental mode relaunches the agent through a scheduled task that runs with
// the highest rights available to the administrator who created it. A standard
// (child) account can neither delete this task nor end the elevated process it
// starts, so the child cannot stop remote access; the administrator always can.
const taskName = "PCRemote"

func taskInstalled() bool {
	return hidden(exec.Command("schtasks", "/Query", "/TN", taskName)).Run() == nil
}

func (a *app) installTask() error {
	exe, err := a.installSelf()
	if err != nil {
		return err
	}
	return hidden(exec.Command("schtasks", "/Create", "/TN", taskName,
		"/TR", `"`+exe+`" -quiet`, "/SC", "ONLOGON", "/RL", "HIGHEST", "/F")).Run()
}

func removeTask() error {
	if !taskInstalled() {
		return nil
	}
	return hidden(exec.Command("schtasks", "/Delete", "/TN", taskName, "/F")).Run()
}

func singleInstance(wait bool) bool {
	name, _ := windows.UTF16PtrFromString(`Local\PCRemoteAgent`)
	for i := 0; ; i++ {
		h, err := windows.CreateMutex(nil, false, name)
		if err == nil {
			return true
		}
		if h != 0 {
			windows.CloseHandle(h)
		}
		if !wait || i > 50 {
			return false
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// trimMemory keeps the idle footprint small: a cap so the garbage collector
// runs sooner, and giving memory back to Windows whenever nobody is connected.
// During a session capture buffers are reused, so this does not slow it down.
func (a *app) trimMemory() {
	debug.SetGCPercent(40)
	debug.SetMemoryLimit(128 << 20)
	for {
		time.Sleep(30 * time.Second)
		a.mu.Lock()
		idle := a.srv == nil || !a.active
		a.mu.Unlock()
		if idle {
			debug.FreeOSMemory()
		}
	}
}

func main() {
	enableDPIAwareness()
	if !singleInstance(slices.Contains(os.Args, "-wait")) {
		message("PC Remote уже запущен. Его значок рядом с часами.")
		return
	}
	base, err := os.UserConfigDir()
	if err != nil {
		message("Не найдена папка настроек: " + err.Error())
		return
	}
	a := &app{dir: filepath.Join(base, "PCRemote")}
	os.MkdirAll(a.dir, 0o700)
	if f, err := os.Create(filepath.Join(a.dir, "log.txt")); err == nil {
		log.SetOutput(f)
	}
	if err := a.load(); err != nil {
		message("Не удалось прочитать или сохранить настройки в " + a.dir + ":\n" + err.Error())
		return
	}
	go a.trimMemory()
	systray.Run(func() { a.ready(!slices.Contains(os.Args, "-quiet")) }, nil)
}

// guard blocks a sensitive action in parental mode unless the program runs as
// administrator, and points the way to elevate.
func (a *app) guard() bool {
	if a.cfg.Locked && !elevated() {
		message("Включена родительская защита. Остановить программу, выключить доступ или сменить код можно только с правами администратора.\n\nВыберите «Перезапустить от администратора» — потребуется пароль администратора.")
		return false
	}
	return true
}

func (a *app) ready(showCode bool) {
	systray.SetIcon(iconOff)
	a.status = systray.AddMenuItem("Подключение к сети…", "")
	a.status.Disable()
	systray.AddSeparator()
	code := systray.AddMenuItem("Показать код доступа", "")
	a.kick = systray.AddMenuItem("Отключить того, кто подключён", "")
	enabled := systray.AddMenuItemCheckbox("Разрешить удалённый доступ", "", true)
	auto := systray.AddMenuItemCheckbox("Запускать вместе с Windows", "", a.autostart())
	lock := systray.AddMenuItemCheckbox("Родительская защита (только администратор)", "", a.cfg.Locked)
	systray.AddSeparator()
	admin := systray.AddMenuItem("Перезапустить от администратора", "")
	if elevated() {
		admin.Hide()
	}
	reset := systray.AddMenuItem("Сменить код доступа…", "")
	systray.AddSeparator()
	quit := systray.AddMenuItem("Выход", "")

	a.refreshInstall() // keep the autostart copy current when a new build is run
	if err := a.start(); err != nil {
		log.Printf("start: %v", err)
	}
	if showCode {
		a.showCode()
	}

	go func() {
		for {
			select {
			case <-code.ClickedCh:
				a.showCode()
			case <-a.kick.ClickedCh:
				a.mu.Lock()
				srv := a.srv
				a.mu.Unlock()
				if srv != nil {
					srv.disconnect()
				}
			case <-enabled.ClickedCh:
				if !a.guard() {
					continue
				}
				if enabled.Checked() {
					enabled.Uncheck()
					a.stop()
				} else {
					enabled.Check()
					a.start()
				}
			case <-lock.ClickedCh:
				if !elevated() {
					message("Включать и выключать родительскую защиту можно только с правами администратора.\n\nВыберите «Перезапустить от администратора».")
					continue
				}
				want := !lock.Checked()
				if !want && !ask("Выключить родительскую защиту? Программу снова можно будет закрыть обычным способом.") {
					continue
				}
				a.cfg.Locked = want
				if err := a.save(); err != nil {
					message("Не удалось сохранить настройку: " + err.Error())
					continue
				}
				var err error
				if want {
					err = a.installTask()
				} else {
					err = removeTask()
				}
				if err != nil {
					message("Защита сохранена, но автозапуск через планировщик изменить не удалось: " + err.Error())
				}
				if want {
					lock.Check()
					message("Родительская защита включена. Пока она активна, ребёнок (обычная учётная запись) не сможет закрыть программу или выключить доступ без пароля администратора.")
				} else {
					lock.Uncheck()
				}
			case <-auto.ClickedCh:
				if !a.guard() {
					continue
				}
				on := !auto.Checked()
				if err := a.setAutostart(on); err != nil {
					message("Не удалось изменить автозапуск: " + err.Error())
				} else if on {
					auto.Check()
					message("Автозапуск включён.\n\nПрограмма скопирована в постоянную папку и будет сама запускаться при входе в Windows — даже если исходный файл в «Загрузках» удалить или переместить.")
				} else {
					auto.Uncheck()
				}
			case <-admin.ClickedCh:
				exe, _ := os.Executable()
				if shellOpen("runas", exe, "-quiet -wait") == nil {
					a.stop()
					systray.Quit()
				}
			case <-reset.ClickedCh:
				if !a.guard() {
					continue
				}
				if !ask("Создать новый код? Все устройства со старым кодом потеряют доступ.") {
					continue
				}
				on := enabled.Checked()
				a.stop()
				a.cfg.Code = newCode()
				if err := a.save(); err != nil {
					message("Не удалось сохранить новый код: " + err.Error())
				}
				if on {
					a.start()
				}
				a.showCode()
			case <-quit.ClickedCh:
				if !a.guard() {
					continue
				}
				a.stop()
				systray.Quit()
			}
		}
	}()
}
