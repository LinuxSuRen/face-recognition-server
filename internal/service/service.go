// Package service manages the face-recognition-server systemd unit.
package service

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	DefaultName        = "face-recognition-server"
	DefaultDescription = "Face Recognition Server"
	DocumentationURL   = "https://github.com/LinuxSuRen/face-recognition-server"
	scopeUser          = "user"
	scopeSystem        = "system"
)

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
var validEnvKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Options describes how the service should be installed.
type Options struct {
	Name        string
	Scope       string
	User        string
	WorkDir     string
	UnitDir     string
	Executable  string
	Addr        string
	DataDir     string
	ModelsDir   string
	ORTLib      string
	EnvFile     string
	Env         []string
	Description string
	Start       bool
	Force       bool
	DryRun      bool
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(value string) error {
	*s = append(*s, value)
	return nil
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func executablePath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		return resolved
	}
	return exe
}

func currentUsername() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return "root"
}

func defaultWorkDir() string {
	if exe := executablePath(); exe != "" {
		return filepath.Dir(exe)
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "/"
}

func homeUnitDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "systemd", "user")
	}
	return filepath.Join("/tmp", "face-recognition-systemd-user")
}

func defaultUnitDir(scope string) string {
	if scope == scopeSystem {
		return "/etc/systemd/system"
	}
	return homeUnitDir()
}

// DefaultInstallOptions returns the defaults used by install-service.
func DefaultInstallOptions() Options {
	return Options{
		Name:        DefaultName,
		Scope:       scopeUser,
		User:        currentUsername(),
		WorkDir:     defaultWorkDir(),
		Executable:  executablePath(),
		Addr:        envOr("FACE_RECOGNITION_ADDR", ":8080"),
		DataDir:     "data",
		ModelsDir:   envOr("FACE_RECOGNITION_MODELS", "models"),
		ORTLib:      envOr("FACE_RECOGNITION_ORT_LIB", "onnxruntime-lib/libonnxruntime.so"),
		Description: DefaultDescription,
		Start:       true,
	}
}

// ParseInstallArgs parses the install-service options.
func ParseInstallArgs(args []string) (Options, error) {
	opt := DefaultInstallOptions()
	fs := flag.NewFlagSet("install-service", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	noStart := false
	var extra stringList
	fs.StringVar(&opt.Name, "name", opt.Name, "服务名")
	fs.StringVar(&opt.Scope, "scope", opt.Scope, "服务范围：user 或 system")
	fs.StringVar(&opt.User, "user", opt.User, "system 服务运行用户")
	fs.StringVar(&opt.WorkDir, "workdir", opt.WorkDir, "服务工作目录")
	fs.StringVar(&opt.UnitDir, "unit-dir", opt.UnitDir, "systemd unit 目录")
	fs.StringVar(&opt.Executable, "bin", opt.Executable, "可执行文件路径")
	fs.StringVar(&opt.Addr, "addr", opt.Addr, "监听地址")
	fs.StringVar(&opt.DataDir, "data", opt.DataDir, "数据目录")
	fs.StringVar(&opt.ModelsDir, "models", opt.ModelsDir, "ONNX 模型目录")
	fs.StringVar(&opt.ORTLib, "ort-lib", opt.ORTLib, "ONNX Runtime 动态库")
	fs.StringVar(&opt.EnvFile, "env-file", "", "额外环境变量文件")
	fs.StringVar(&opt.Description, "description", opt.Description, "服务描述")
	fs.Var(&extra, "env", "额外环境变量 KEY=VALUE，可重复")
	fs.BoolVar(&noStart, "no-start", false, "只启用服务，不立即启动")
	fs.BoolVar(&opt.Force, "force", false, "覆盖已存在的 unit 文件")
	fs.BoolVar(&opt.DryRun, "dry-run", false, "只打印 unit 和命令")
	if err := fs.Parse(args); err != nil {
		return opt, err
	}
	if fs.NArg() > 0 {
		return opt, fmt.Errorf("不支持的位置参数: %s", strings.Join(fs.Args(), " "))
	}
	opt.Start = !noStart
	opt.Env = append([]string(nil), extra...)
	if err := validate(&opt); err != nil {
		return opt, err
	}
	return opt, nil
}

func InstallFromArgs(args []string) error {
	opt, err := ParseInstallArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		PrintUsage(os.Stdout)
		return nil
	}
	if err != nil {
		return err
	}
	return install(opt, realRunner(opt.Scope))
}

func UninstallFromArgs(args []string) error {
	opt, err := parseSimpleArgs("uninstall-service", args)
	if errors.Is(err, flag.ErrHelp) {
		PrintUsage(os.Stdout)
		return nil
	}
	if err != nil {
		return err
	}
	return uninstall(opt, realRunner(opt.Scope))
}

func RestartFromArgs(args []string) error {
	opt, err := parseSimpleArgs("restart", args)
	if errors.Is(err, flag.ErrHelp) {
		PrintUsage(os.Stdout)
		return nil
	}
	if err != nil {
		return err
	}
	if opt.DryRun {
		fmt.Printf("systemctl %srestart %s.service\n", systemctlPrefix(opt.Scope), opt.Name)
		return nil
	}
	if err := realRunner(opt.Scope)("restart", opt.Name+".service"); err != nil {
		return err
	}
	fmt.Printf("已重启 %s.service；查看状态: %s\n", opt.Name, statusHint(opt.Scope, opt.Name))
	return nil
}

func parseSimpleArgs(command string, args []string) (Options, error) {
	opt := DefaultInstallOptions()
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opt.Name, "name", opt.Name, "服务名")
	fs.StringVar(&opt.Scope, "scope", opt.Scope, "服务范围：user 或 system")
	fs.StringVar(&opt.UnitDir, "unit-dir", opt.UnitDir, "systemd unit 目录")
	fs.BoolVar(&opt.DryRun, "dry-run", false, "只打印命令")
	if err := fs.Parse(args); err != nil {
		return opt, err
	}
	if fs.NArg() > 0 {
		return opt, fmt.Errorf("不支持的位置参数: %s", strings.Join(fs.Args(), " "))
	}
	if err := validateCommon(&opt); err != nil {
		return opt, err
	}
	if opt.UnitDir == "" {
		opt.UnitDir = defaultUnitDir(opt.Scope)
	}
	abs, err := filepath.Abs(opt.UnitDir)
	if err != nil {
		return opt, fmt.Errorf("unit 目录不合法: %w", err)
	}
	opt.UnitDir = abs
	return opt, nil
}

// Dispatch routes a top-level subcommand; handled=false means start the server.
func Dispatch(args []string) (handled bool, err error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "install-service", "install":
		return true, InstallFromArgs(args[1:])
	case "uninstall-service", "uninstall":
		return true, UninstallFromArgs(args[1:])
	case "restart":
		return true, RestartFromArgs(args[1:])
	default:
		return false, nil
	}
}

func validate(opt *Options) error {
	if err := validateCommon(opt); err != nil {
		return err
	}
	if opt.WorkDir == "" {
		opt.WorkDir = defaultWorkDir()
	}
	absWork, err := filepath.Abs(opt.WorkDir)
	if err != nil {
		return fmt.Errorf("工作目录不合法: %w", err)
	}
	opt.WorkDir = absWork
	if opt.Executable == "" {
		opt.Executable = executablePath()
	}
	if opt.Executable == "" {
		return errors.New("无法定位当前可执行文件，请用 -bin 指定")
	}
	absBin, err := filepath.Abs(opt.Executable)
	if err != nil {
		return fmt.Errorf("可执行文件路径不合法: %w", err)
	}
	opt.Executable = absBin
	if _, err := os.Stat(opt.Executable); err != nil {
		return fmt.Errorf("可执行文件不存在: %w", err)
	}
	opt.DataDir = resolvePath(opt.WorkDir, opt.DataDir)
	opt.ModelsDir = resolvePath(opt.WorkDir, opt.ModelsDir)
	opt.ORTLib = resolvePath(opt.WorkDir, opt.ORTLib)
	if opt.EnvFile != "" {
		opt.EnvFile = resolvePath(opt.WorkDir, opt.EnvFile)
		if !opt.DryRun {
			if _, err := os.Stat(opt.EnvFile); err != nil {
				return fmt.Errorf("环境变量文件不存在: %w", err)
			}
		}
	}
	if opt.UnitDir == "" {
		opt.UnitDir = defaultUnitDir(opt.Scope)
	}
	absUnit, err := filepath.Abs(opt.UnitDir)
	if err != nil {
		return fmt.Errorf("unit 目录不合法: %w", err)
	}
	opt.UnitDir = absUnit
	if strings.TrimSpace(opt.Addr) == "" {
		return errors.New("监听地址不能为空")
	}
	for _, entry := range opt.Env {
		if err := validateEnvEntry(entry); err != nil {
			return err
		}
	}
	return nil
}

func validateCommon(opt *Options) error {
	opt.Name = strings.TrimSuffix(strings.TrimSpace(opt.Name), ".service")
	if !validName.MatchString(opt.Name) {
		return fmt.Errorf("服务名不合法 %q：只允许字母、数字、点、下划线和短横线，且以字母或数字开头", opt.Name)
	}
	switch opt.Scope {
	case "", scopeUser:
		opt.Scope = scopeUser
	case scopeSystem:
		opt.Scope = scopeSystem
	default:
		return fmt.Errorf("服务范围只支持 user 或 system，收到 %q", opt.Scope)
	}
	if opt.Scope == scopeSystem {
		if strings.TrimSpace(opt.User) == "" || strings.ContainsAny(opt.User, " \t\r\n") {
			return fmt.Errorf("运行用户不合法 %q", opt.User)
		}
	} else {
		opt.User = ""
	}
	if strings.ContainsAny(opt.Description, "\x00\r\n") {
		return errors.New("服务描述不能包含换行")
	}
	return nil
}

func resolvePath(base, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = "."
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(base, value)
	}
	if abs, err := filepath.Abs(value); err == nil {
		return abs
	}
	return value
}

func validateEnvEntry(entry string) error {
	i := strings.IndexByte(entry, '=')
	if i <= 0 {
		return fmt.Errorf("环境变量需为 KEY=VALUE: %q", entry)
	}
	key := entry[:i]
	if !validEnvKey.MatchString(key) {
		return fmt.Errorf("环境变量名不合法: %q", key)
	}
	if strings.ContainsAny(entry[i+1:], "\x00\r\n") {
		return fmt.Errorf("环境变量 %s 的值包含换行", key)
	}
	return nil
}

// RenderUnit renders the systemd unit for the given options.
func RenderUnit(opt Options) (string, error) {
	if err := validateCommon(&opt); err != nil {
		return "", err
	}
	if opt.WorkDir == "" {
		return "", errors.New("工作目录不能为空")
	}
	if opt.Executable == "" {
		return "", errors.New("可执行文件不能为空")
	}
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s\n", opt.Description)
	fmt.Fprintf(&b, "Documentation=%s\n", DocumentationURL)
	b.WriteString("After=network.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	if opt.Scope == scopeSystem {
		fmt.Fprintf(&b, "User=%s\n", opt.User)
	}
	workDir, err := unitPath(opt.WorkDir)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "WorkingDirectory=%s\n", workDir)
	fmt.Fprintf(&b, "ExecStart=%s\n", quote(opt.Executable))
	for _, entry := range unitEnvironment(opt) {
		fmt.Fprintf(&b, "Environment=%s\n", quote(entry))
	}
	if opt.EnvFile != "" {
		envFile, err := unitPath(opt.EnvFile)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "EnvironmentFile=%s\n", envFile)
	}
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=3s\n")
	b.WriteString("KillMode=process\n")
	b.WriteString("TimeoutStopSec=30s\n\n")
	b.WriteString("[Install]\n")
	if opt.Scope == scopeSystem {
		b.WriteString("WantedBy=multi-user.target\n")
	} else {
		b.WriteString("WantedBy=default.target\n")
	}
	return b.String(), nil
}

func unitEnvironment(opt Options) []string {
	env := map[string]string{
		"FACE_RECOGNITION_ADDR":    opt.Addr,
		"FACE_RECOGNITION_DB":      filepath.Join(opt.DataDir, "faces.sqlite3"),
		"FACE_RECOGNITION_MODELS":  opt.ModelsDir,
		"FACE_RECOGNITION_ORT_LIB": opt.ORTLib,
	}
	for _, entry := range opt.Env {
		if i := strings.IndexByte(entry, '='); i > 0 {
			env[entry[:i]] = entry[i+1:]
		}
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		out = append(out, key+"="+env[key])
	}
	return out
}

func install(opt Options, run func(args ...string) error) error {
	unit, err := RenderUnit(opt)
	if err != nil {
		return err
	}
	unitPath := filepath.Join(opt.UnitDir, opt.Name+".service")
	if opt.DryRun {
		fmt.Printf("--- %s ---\n%s\n", unitPath, unit)
		fmt.Printf("systemctl %sdaemon-reload\n", systemctlPrefix(opt.Scope))
		fmt.Printf("systemctl %senable %s.service\n", systemctlPrefix(opt.Scope), opt.Name)
		if opt.Start {
			fmt.Printf("systemctl %sstart %s.service\n", systemctlPrefix(opt.Scope), opt.Name)
		}
		return nil
	}
	if opt.Scope == scopeSystem && os.Geteuid() != 0 {
		return errors.New("安装 system 服务需要 root 权限，请使用 sudo，或改用 -scope user")
	}
	if _, err := os.Stat(unitPath); err == nil && !opt.Force {
		return fmt.Errorf("%s 已存在；如需覆盖请加 -force", unitPath)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("检查 %s 失败: %w", unitPath, err)
	}
	if err := os.MkdirAll(opt.UnitDir, 0o755); err != nil {
		return fmt.Errorf("创建 %s 失败: %w", opt.UnitDir, err)
	}
	if err := writeFileAtomic(unitPath, []byte(unit), 0o644); err != nil {
		return fmt.Errorf("写入 %s 失败: %w", unitPath, err)
	}
	fmt.Printf("已写入 %s\n", unitPath)
	if err := run("daemon-reload"); err != nil {
		return err
	}
	if err := run("enable", opt.Name+".service"); err != nil {
		return err
	}
	if opt.Start {
		if err := run("start", opt.Name+".service"); err != nil {
			return fmt.Errorf("服务已启用但启动失败: %w", err)
		}
	}
	fmt.Printf("完成。查看状态: %s\n", statusHint(opt.Scope, opt.Name))
	if opt.Scope == scopeUser {
		fmt.Println("提示：若希望退出登录后服务继续运行，请执行 loginctl enable-linger $USER")
	}
	return nil
}

func uninstall(opt Options, run func(args ...string) error) error {
	unitPath := filepath.Join(opt.UnitDir, opt.Name+".service")
	if opt.DryRun {
		fmt.Printf("systemctl %sdisable --now %s.service\n", systemctlPrefix(opt.Scope), opt.Name)
		fmt.Printf("rm -f %s\n", unitPath)
		fmt.Printf("systemctl %sdaemon-reload\n", systemctlPrefix(opt.Scope))
		return nil
	}
	if opt.Scope == scopeSystem && os.Geteuid() != 0 {
		return errors.New("卸载 system 服务需要 root 权限，请使用 sudo，或改用 -scope user")
	}
	if _, err := os.Stat(unitPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("未找到已安装的服务: %s", unitPath)
		}
		return fmt.Errorf("检查 %s 失败: %w", unitPath, err)
	}
	if err := run("disable", "--now", opt.Name+".service"); err != nil {
		fmt.Fprintf(os.Stderr, "警告: 停止/禁用服务失败，将继续移除 unit: %v\n", err)
	}
	if err := os.Remove(unitPath); err != nil {
		return fmt.Errorf("删除 %s 失败: %w", unitPath, err)
	}
	if err := run("daemon-reload"); err != nil {
		return err
	}
	fmt.Printf("已卸载 %s（数据目录和可执行文件保留）\n", opt.Name)
	return nil
}

func realRunner(scope string) func(args ...string) error {
	return func(args ...string) error {
		bin, err := exec.LookPath("systemctl")
		if err != nil {
			return fmt.Errorf("找不到 systemctl；该子命令仅支持 systemd Linux: %w", err)
		}
		full := append([]string{}, args...)
		if scope == scopeUser {
			full = append([]string{"--user"}, full...)
		}
		cmd := exec.Command(bin, full...)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		cmd.Env = os.Environ()
		if scope == scopeUser && os.Getenv("XDG_RUNTIME_DIR") == "" {
			dir := fmt.Sprintf("/run/user/%d", os.Getuid())
			if _, err := os.Stat(dir); err == nil {
				cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+dir)
			}
		}
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("systemctl %s 失败: %w", strings.Join(full, " "), err)
		}
		return nil
	}
}

func systemctlPrefix(scope string) string {
	if scope == scopeUser {
		return "--user "
	}
	return ""
}

func statusHint(scope, name string) string {
	if scope == scopeUser {
		return "systemctl --user status " + name + ".service"
	}
	return "systemctl status " + name + ".service"
}

func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `$`, `$$`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	return `"` + s + `"`
}

// unitPath renders a path for WorkingDirectory=/EnvironmentFile=. Unlike
// ExecStart=, these settings do not accept shell-style quoting: a quoted
// path is interpreted literally and rejected as "not absolute". Spaces are
// accepted unquoted by systemd; percent signs still need specifier escaping.
func unitPath(path string) (string, error) {
	if path == "" || strings.TrimSpace(path) != path {
		return "", fmt.Errorf("systemd 路径不能为空或包含首尾空白: %q", path)
	}
	if strings.ContainsAny(path, "\x00\r\n") {
		return "", fmt.Errorf("systemd 路径包含控制字符: %q", path)
	}
	return strings.ReplaceAll(path, "%", "%%"), nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".face-service-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// PrintUsage prints the service subcommand help.
func PrintUsage(w io.Writer) {
	_, _ = io.WriteString(w, `用法:
  server install-service [选项]     安装 systemd 服务
  server uninstall-service [选项]   停止、禁用并移除 unit（保留数据和二进制）
  server restart [选项]             重启已安装的服务

install-service 选项:
  -name string         服务名，默认 face-recognition-server
  -scope user|system   用户级/系统级，默认 user
  -user string         system 服务的运行用户
  -workdir string      工作目录，默认可执行文件所在目录
  -bin string          可执行文件，默认当前进程
  -addr string         监听地址，默认 $FACE_RECOGNITION_ADDR 或 :8080
  -data string         数据目录，默认 <workdir>/data
  -models string       ONNX 模型目录，默认 <workdir>/models
  -ort-lib string      ONNX Runtime 动态库，默认 <workdir>/onnxruntime-lib/libonnxruntime.so
  -env KEY=VALUE       额外环境变量，可重复
  -env-file string     额外环境变量文件（存放 OIDC/管理员密码等敏感值）
  -unit-dir string     unit 目录，user 默认 ~/.config/systemd/user，system 默认 /etc/systemd/system
  -description string  服务描述
  -no-start            只 enable，不立即 start
  -force               覆盖已存在的 unit
  -dry-run             只打印 unit 和命令，不写文件

uninstall-service / restart 选项:
  -name string
  -scope user|system
  -unit-dir string
  -dry-run

示例:
  # 用户级服务（无需 root），数据/模型保持在应用目录
  ./server install-service -scope user -addr 127.0.0.1:8090

  # 系统级服务
  sudo ./server install-service -scope system -user deploy \
    -addr :8090 -data /home/deploy/.local/share/face-recognition-server \
    -models /opt/face/models -ort-lib /opt/face/onnxruntime-lib/libonnxruntime.so

  ./server restart
  ./server uninstall-service
`)
}
