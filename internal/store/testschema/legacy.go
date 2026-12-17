// Package testschema 只用于在临时库还原历史迁移起点。
package testschema

// Version 是测试独立断言的目标版本，不从待测迁移目录推导。
const Version = 37

// 先移除设备相关对象，再按各历史版本还原原有工单、费用与收件结构。
const DropCloud = "DROP TABLE cloud_evidence;"
const DropTransfer = DropCloud + "DROP TABLE transfers;"
const DropDevice = DropTransfer + `DROP TABLE workspace_writers; DROP VIEW detached_roles; DROP TABLE role_dispatch; DROP TABLE role_sessions;
DROP TABLE continuations; DROP TABLE losses;
DROP TRIGGER invalidate_connection;
DROP TABLE control_message_conflicts; DROP TABLE control_messages; DROP TABLE device_connections;
DROP TABLE device_keys; DROP TABLE devices;`
