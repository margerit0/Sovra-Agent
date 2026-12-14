package runner

// 受控替身须证明整个 Job 独占，不允许脱离，丢失观察句柄也不隐式杀进程。
const TreeKind = "job"

func contained(p TreeProof) bool {
	return p.Kind == TreeKind && p.NoBreakaway && p.SurvivesClose && p.Complete
}
