// Package testschema 只用于在临时库还原历史迁移起点。
package testschema

// Version 是测试独立断言的目标版本，不从待测迁移目录推导。
const Version = 31

// 先移除设备相关对象，再按各历史版本还原原有工单、费用与收件结构。
const DropDevice = `DROP TABLE device_keys; DROP TABLE devices;`
