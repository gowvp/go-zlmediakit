package bad

type T struct{}

func NoDoc() {}

// only english comment
func EnglishDoc() {}

func (t T) NoDocMethod() {}

// 有中文注释，不应报告。
func Fine() {}
