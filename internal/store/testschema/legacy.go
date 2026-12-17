// Package testschema 只用于在临时库还原历史迁移起点。
package testschema

// Version 是测试独立断言的目标版本，不从待测迁移目录推导。
const Version = 42

// 先移除设备相关对象，再按各历史版本还原原有工单、费用与收件结构。
const DropContinuity = "DROP TRIGGER continuity_provider_id; DROP TRIGGER continuity_ticket_id; DROP TRIGGER continuity_switch_receipt; DROP TRIGGER continuity_switch_id; DROP TRIGGER continuity_request_id; DROP TABLE continuity_settings; DROP TABLE continuity_requests;"
const DropSwitchBack = DropContinuity + "DROP TABLE session_switches;"
const DropPull = DropSwitchBack + "DROP TABLE pull_grant_changes; DROP TABLE pull_grants; DROP TABLE pull_deliveries;"
const DropReconnect = DropPull + "DROP TABLE remote_checks; DROP TABLE remote_sync;"
const DropRetention = DropReconnect + "DROP TRIGGER evidence_end; DROP INDEX evidence_due; ALTER TABLE cloud_evidence DROP COLUMN reason; ALTER TABLE cloud_evidence DROP COLUMN ended_ms; ALTER TABLE cloud_evidence DROP COLUMN policy_revision; DROP VIEW current_retention; DROP TABLE evidence_retention;"
const DropCloud = DropRetention + "DROP TABLE cloud_evidence;"
const DropTransfer = DropCloud + "DROP TABLE transfers;"
const DropDevice = DropTransfer + `DROP TABLE workspace_writers; DROP VIEW detached_roles; DROP TABLE role_dispatch; DROP TABLE role_sessions;
DROP TABLE continuations; DROP TABLE losses;
DROP TRIGGER invalidate_connection;
DROP TABLE control_message_conflicts; DROP TABLE control_messages; DROP TABLE device_connections;
DROP TABLE device_keys; DROP TABLE devices;`
