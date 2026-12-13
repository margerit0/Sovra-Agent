package provider

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"unicode/utf8"
)

// MaxManagedBytes 限制一次显式获准的脱敏配置观测，不接收客户端原始配置或日志。
const MaxManagedBytes = 64 << 10

var errManaged = errors.New("获准配置的观测格式无效")

// DecodeManaged 解析受信接入端明确提供的元数据文件；解析本身不授予信任。
// 格式沿用 Observation，不另建 Profile 或偏好。设备、配置修订和客户端必须
// 来自实际观测，未知字段不从预期补齐，也不从管理工具、模型名或代理地址推断。
// 不认识的字段（包括凭据、脚本、Trusted、LocalRef）以及重复键一律拒绝。
func DecodeManaged(data []byte) (Observation, error) {
	if len(data) > MaxManagedBytes || !utf8.Valid(data) {
		return Observation{}, errManaged
	}
	fields, err := managedObject(data, []string{
		"runner_id", "profile_id", "profile_revision", "client", "client_version", "manager",
		"forwarded", "auth_class", "possible_routes", "constrained", "evidence_ref", "observed_at",
	})
	if err != nil {
		return Observation{}, errManaged
	}
	var rawRoutes []json.RawMessage
	if raw := fields["possible_routes"]; raw != nil {
		if err = json.Unmarshal(raw, &rawRoutes); err != nil || len(rawRoutes) > 256 {
			return Observation{}, errManaged
		}
	}
	routes := make([]Route, len(rawRoutes))
	for i, raw := range rawRoutes {
		routeFields, err := managedObject(raw, []string{"service", "account_ref", "billing"})
		if err != nil || json.Unmarshal(raw, &routes[i]) != nil {
			return Observation{}, errManaged
		}
		if missingManagedField(routeFields["billing"]) {
			routes[i].Billing = "unknown"
		}
	}
	var o Observation
	if err = json.Unmarshal(data, &o); err != nil {
		return Observation{}, errManaged
	}
	if missingManagedField(fields["manager"]) {
		o.Manager = "unknown"
	}
	if missingManagedField(fields["auth_class"]) {
		o.AuthClass = "unknown"
	}
	o.PossibleRoutes = routes
	if !validObservation(&o) {
		return Observation{}, errManaged
	}
	o.ObservedAt = o.ObservedAt.UTC()
	return o, nil
}

func missingManagedField(raw json.RawMessage) bool {
	return raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// 逐个读键，避免 encoding/json 的重复键覆盖和不区分大小写匹配改变事实。
// 路径只接受扁平 tuple，未知嵌套对象不会被递归解释或执行。
func managedObject(data []byte, allowed []string) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errManaged
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		token, err = d.Token()
		key, ok := token.(string)
		if err != nil || !ok || !slices.Contains(allowed, key) || fields[key] != nil {
			return nil, errManaged
		}
		var raw json.RawMessage
		if err = d.Decode(&raw); err != nil {
			return nil, errManaged
		}
		fields[key] = raw
	}
	if token, err = d.Token(); err != nil || token != json.Delim('}') {
		return nil, errManaged
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, errManaged
	}
	return fields, nil
}

// ReadProblem 仅由设备接入端设置，不能由 JSON 声明；失败不冒充实际观测。
func managedReadProblem(code string) (Diagnostic, bool) {
	var action string
	switch code {
	case "config_not_approved":
		action = "该设备未登记原配置修订的获准观测文件；请明确提供，不扫描私人配置或使用其他默认。"
	case "config_unavailable":
		action = "原配置的获准观测文件当前不可读；恢复该引用后重新核对，不降低选择层。"
	case "config_invalid":
		action = "获准文件无法解析为脱敏观测；修正格式或补充只读证据，不回显原文或执行脚本。"
	case "config_changed":
		action = "获准引用的目录、文件身份或读取期间内容发生变化；核对原文件后再检查。"
	default:
		return Diagnostic{}, false
	}
	return Diagnostic{Code: code, NextAction: action}, true
}
