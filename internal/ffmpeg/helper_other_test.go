//go:build !unix

package ffmpeg

// runIgnoreTerm 在非 Unix 平台上没有对应的信号语义，相关用例不会用到它。
func runIgnoreTerm() int {
	return 96
}
