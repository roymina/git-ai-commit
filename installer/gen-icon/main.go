package main

import (
	"flag"
	"fmt"
	"os"

	"git-ai-commit/internal/shellmenu"
)

func main() {
	var outDir string
	flag.StringVar(&outDir, "out", ".", "输出 gix.ico 的目标目录")
	flag.Parse()

	path, err := shellmenu.EnsureIconFile(outDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "生成 gix.ico 失败: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(path)
}
