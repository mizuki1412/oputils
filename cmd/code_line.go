package cmd

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

type commentStyle struct{ line, blockStart, blockEnd string }

var (
	cStyle    = commentStyle{"//", "/*", "*/"}
	hashStyle = commentStyle{"#", "", ""}
	sqlStyle  = commentStyle{"--", "/*", "*/"}
	htmlStyle = commentStyle{"", "<!--", "-->"}
)

// 未列出的扩展名视为非代码文件，直接跳过
var codeComments = map[string]commentStyle{
	".go": cStyle, ".js": cStyle, ".jsx": cStyle, ".ts": cStyle, ".tsx": cStyle,
	".vue": cStyle, ".java": cStyle, ".kt": cStyle, ".kts": cStyle, ".cs": cStyle,
	".c": cStyle, ".h": cStyle, ".cc": cStyle, ".cpp": cStyle, ".hpp": cStyle,
	".rs": cStyle, ".swift": cStyle, ".scala": cStyle, ".php": cStyle, ".dart": cStyle,
	".proto": cStyle, ".groovy": cStyle, ".gradle": cStyle, ".css": cStyle,
	".scss": cStyle, ".less": cStyle,

	".py": hashStyle, ".sh": hashStyle, ".bash": hashStyle, ".zsh": hashStyle,
	".ps1": hashStyle, ".yml": hashStyle, ".yaml": hashStyle, ".rb": hashStyle,
	".pl": hashStyle, ".r": hashStyle, ".toml": hashStyle, ".properties": hashStyle,

	".sql": sqlStyle, ".lua": sqlStyle, ".hs": sqlStyle, ".elm": sqlStyle,

	".html": htmlStyle, ".htm": htmlStyle, ".xml": htmlStyle,
}

// 产物目录，整个目录跳过
var artifactDirs = map[string]bool{
	"node_modules": true, "dist": true, "build": true, "target": true,
	"out": true, "bin": true, "obj": true, "coverage": true,
}

func CodeLineCmd() *cobra.Command {
	codeLineCmd := &cobra.Command{
		Use: "code-line",
		Run: func(cmd *cobra.Command, args []string) {
			root, _ := cmd.Flags().GetString("path")
			stat := map[string]int{}
			_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				name := d.Name()
				if d.IsDir() {
					// 跳过产物目录、node_modules 与隐藏目录（.git、.idea 等）
					if path != root && (artifactDirs[name] || strings.HasPrefix(name, ".")) {
						return filepath.SkipDir
					}
					return nil
				}
				if strings.HasPrefix(name, ".") {
					return nil
				}
				ext := strings.ToLower(filepath.Ext(path))
				if style, ok := codeComments[ext]; ok {
					stat[ext[1:]] += countCodeLine(path, style)
				}
				return nil
			})

			names := make([]string, 0, len(stat))
			total := 0
			for name, n := range stat {
				names = append(names, name)
				total += n
			}
			sort.Strings(names)
			for _, name := range names {
				fmt.Printf("%-12s %d\n", name, stat[name])
			}
			fmt.Printf("%-12s %d\n", "total", total)
		},
	}
	codeLineCmd.Flags().StringP("path", "p", ".", "统计的目录或文件")
	return codeLineCmd
}

// 只统计非空且非纯注释的行；行尾注释算代码行
// shortcut: 不解析字符串内的注释符号，遇到 "/*" 之类的字面量会多算/少算，需要精确统计时改用 AST 解析
func countCodeLine(path string, style commentStyle) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()

	count := 0
	inBlock := false
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		// 剥掉行首的块注释（可能跨行、可能一行内闭合）
		for {
			if inBlock {
				i := strings.Index(line, style.blockEnd)
				if i < 0 {
					line = ""
					break
				}
				inBlock = false
				line = strings.TrimSpace(line[i+len(style.blockEnd):])
				continue
			}
			if style.blockStart != "" && strings.HasPrefix(line, style.blockStart) {
				inBlock = true
				line = line[len(style.blockStart):]
				continue
			}
			break
		}
		if line == "" || (style.line != "" && strings.HasPrefix(line, style.line)) {
			continue
		}
		count++
	}
	return count
}
