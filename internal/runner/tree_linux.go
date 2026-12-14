package runner

// 仅认可替身对整个独占组及后代的核实。单独的父 PID 或可迁出的组不可靠。
const TreeKind = "cgroup"

func contained(p TreeProof) bool {
	return p.Kind == TreeKind && p.NoMigration && p.Descendants && p.Complete
}
