package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"sovra/internal/provider"
	"sovra/internal/store"
)

type configKey struct {
	id       string
	revision int64
	client   string
}

// ConfigFile 是 Runner 内部的获准文件引用，不保存预期路由、偏好或新的配置状态。
// 字段不可由 JSON 填充。普通格式化也不暴露路径或目录身份。
type ConfigFile struct {
	key       configKey
	path      string
	directory string
}

func (ConfigFile) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "runner.ConfigFile") }

var (
	errConfigRef = errors.New("设备配置引用无效；需要明确获准的本机普通文件")
	errObserver  = errors.New("配置观测的设备或目标无效")
)

// AllowConfigFile 只能由受信的设备装配端调用，表示已获准读取这一个脱敏元数据文件。
// 不从客户端目录、环境变量或管理工具私库发现配置，不读取文件正文或创建目录。
// 父目录必须存在并固定身份；文件暂不存在仍保留引用，之后以不可用诊断暂停。
// 这不是管理主体认证、真实客户端准入、费用许可或模型调用授权。
func AllowConfigFile(profile provider.Profile, path string) (ConfigFile, error) {
	target := provider.InspectTarget{RunnerID: "config-registration", Role: "router", Client: profile.Client,
		ProfileID: profile.ID, ProfileRevision: profile.Revision}
	if _, err := provider.Inspect(target, profile, nil); err != nil {
		return ConfigFile{}, errConfigRef
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.HasPrefix(path, "\\\\") ||
		strings.HasPrefix(path, "//") || strings.Contains(filepath.Base(path), ":") || !strings.EqualFold(filepath.Ext(path), ".json") {
		return ConfigFile{}, errConfigRef
	}
	dir := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return ConfigFile{}, errConfigRef
	}
	id, err := directoryID(dir)
	if err != nil {
		return ConfigFile{}, errConfigRef
	}
	return ConfigFile{key: configKey{profile.ID, profile.Revision, profile.Client}, path: path, directory: id}, nil
}

// ConfigObserver 的信任来自受信装配端登记的设备和文件集合，不来自文件内容。
// 此集合只解决设备内引用，选择顺序仍由 SelectionInput 与账本中的原 Binding 决定。
// 登记完成后只读，可供多个角色并发核对；没有客户端、网络、身份刷新或写配置入口。
type ConfigObserver struct {
	runnerID string
	files    map[configKey]ConfigFile
}

func (o ConfigObserver) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "runner.ConfigObserver:"+o.runnerID)
}

func NewConfigObserver(runnerID string, files ...ConfigFile) (*ConfigObserver, error) {
	probe := provider.InspectTarget{RunnerID: runnerID, Role: "router", Client: "codex", ProfileID: "config-registration", ProfileRevision: 1}
	if !validObservationTarget(probe) {
		return nil, errObserver
	}
	o := &ConfigObserver{runnerID: runnerID, files: make(map[configKey]ConfigFile, len(files))}
	for _, file := range files {
		if file.path == "" || file.directory == "" || file.key.id == "" {
			return nil, errConfigRef
		}
		if _, exists := o.files[file.key]; exists {
			return nil, errConfigRef
		}
		o.files[file.key] = file
	}
	return o, nil
}

func validObservationTarget(target provider.InspectTarget) bool {
	_, err := provider.Inspect(target, provider.Profile{ID: target.ProfileID, Revision: target.ProfileRevision,
		Client: target.Client, Manager: "unknown"}, nil)
	return err == nil
}

// Observe 只读取指定设备、客户端和原配置修订的一份获准文件。读取失败返回带固定
// ReadProblem 的观测信封，Inspect 会保留诊断但不生成实际观测；绝不变成未指定。
// 正文中的 Trusted/LocalRef/ReadProblem 均不被接受，实际未知不从 target 补值。
func (o *ConfigObserver) Observe(ctx context.Context, target provider.InspectTarget) (provider.Observation, error) {
	if o == nil || o.runnerID == "" || target.RunnerID != o.runnerID || !validObservationTarget(target) {
		return provider.Observation{}, errObserver
	}
	if err := ctx.Err(); err != nil {
		return provider.Observation{}, err
	}
	failure := func(problem string) (provider.Observation, error) {
		return provider.Observation{Trusted: true, RunnerID: o.runnerID, ProfileID: target.ProfileID,
			ProfileRevision: target.ProfileRevision, Client: target.Client, ReadProblem: problem}, nil
	}
	file, ok := o.files[configKey{target.ProfileID, target.ProfileRevision, target.Client}]
	if !ok {
		return failure("config_not_approved")
	}
	data, problem := file.read()
	if err := ctx.Err(); err != nil {
		return provider.Observation{}, err
	}
	if problem != "" {
		return failure(problem)
	}
	observed, err := provider.DecodeManaged(data)
	if err != nil {
		return failure("config_invalid")
	}
	// 仅这一受信接入点授予来源信任；仍保留文件里的身份供 Inspect 核对错对象。
	observed.Trusted = true
	return observed, nil
}

func (f ConfigFile) read() ([]byte, string) {
	dir, name := filepath.Dir(f.path), filepath.Base(f.path)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, "config_unavailable"
	}
	if resolved != dir {
		return nil, "config_changed"
	}
	id, err := directoryID(dir)
	if err != nil || id != f.directory {
		return nil, "config_changed"
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "config_unavailable"
	}
	defer root.Close()
	// 打开的目录须仍是获准目录，防止验证路径后替换父目录。
	directory, err := root.Open(".")
	if err != nil {
		return nil, "config_unavailable"
	}
	openedID, idErr := identity(directory)
	closeErr := directory.Close()
	if idErr != nil || closeErr != nil || openedID != f.directory {
		return nil, "config_changed"
	}
	before, err := root.Lstat(name)
	if err != nil {
		return nil, "config_unavailable"
	}
	if !before.Mode().IsRegular() {
		return nil, "config_changed"
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, "config_unavailable"
	}
	defer file.Close()
	opened, statErr := file.Stat()
	_, idErr = identity(file) // 复用逐平台的重解析点及多硬链接拒绝。
	if statErr != nil || idErr != nil || !os.SameFile(before, opened) {
		return nil, "config_changed"
	}
	if opened.Size() > provider.MaxManagedBytes {
		return nil, "config_invalid"
	}
	data, err := io.ReadAll(io.LimitReader(file, provider.MaxManagedBytes+1))
	if err != nil {
		return nil, "config_unavailable"
	}
	if len(data) > provider.MaxManagedBytes {
		return nil, "config_invalid"
	}
	after, err := file.Stat()
	named, nameErr := root.Lstat(name)
	if err != nil || nameErr != nil || !os.SameFile(opened, named) || !named.Mode().IsRegular() ||
		after.Size() != opened.Size() || !after.ModTime().Equal(opened.ModTime()) {
		return nil, "config_changed"
	}
	return data, ""
}

// Bind 是受信 Engine 在同机模式下使用的配置接入组合，不接单、不派工、不外发。
// 先只读账本中的原绑定，再在事务外取得设备观测；最终仍由 Store.Bind 在 write
// 内重读并仲裁首次选择、当前工单状态及去重。竞争者不能覆盖已提交的快照。
// SelectionInput 的 nil 只表示调用端确定该层未指定，读取错误从不改写这些引用。
func (o *ConfigObserver) Bind(ctx context.Context, ledger *store.Store, ref store.WorkRef, input provider.SelectionInput) (provider.Selection, error) {
	if o == nil || o.runnerID == "" || ledger == nil || input.RunnerID != o.runnerID {
		return provider.Selection{}, errObserver
	}
	prior, err := ledger.Binding(ctx, ref, input.Role)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return provider.Selection{}, err
	}
	var old *provider.Binding
	var workID string
	if err == nil {
		old, workID = &prior.Binding, prior.Binding.WorkID
	} else {
		work, err := ledger.Work(ctx, ref)
		if err != nil {
			return provider.Selection{}, err
		}
		workID = work.ID
	}
	observing := input
	if old == nil && input.Task == nil {
		observing, err = ledger.WithPreference(ctx, input)
		if err != nil {
			return provider.Selection{}, err
		}
	}
	// 最终 Bind 仍传原输入，写事务重读偏好。并发变更不能沿用旧观测。
	chosen, err := provider.Select(workID, observing, old, nil)
	if err != nil {
		return provider.Selection{}, err
	}
	if chosen.Binding.RunnerID != o.runnerID {
		// 当前阶段没有跨设备身份证明，不读取同名的新设备配置冒充原身份。
		return ledger.Bind(ctx, ref, input, nil)
	}
	observed, err := o.Observe(ctx, chosen.Inspection.Target)
	if err != nil {
		return provider.Selection{}, err
	}
	return ledger.Bind(ctx, ref, input, &observed)
}
