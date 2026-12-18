package runner

// 没有原句柄，WaitForSingleObject 必须返回失败；不触碰任何现有进程。
func failedNativeWait() *nativeTree { return &nativeTree{} }
