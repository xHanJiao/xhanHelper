package logging_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var (
	forbiddenMsgPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(token|password|passwd|secret|api[_-]?key)\b\s*[=:]`),
		regexp.MustCompile(`\b(last_msg|args|cand|raw|trigger|text|body|content|prompt|topic)\s*=\s*%[qs]`),
		regexp.MustCompile(`\btopic\s+%q\b`),
		regexp.MustCompile(`\b(msg\.Content|resp\.Content|tc\.Args)\b`),
		regexp.MustCompile(`(?i)\btruncate\s*:\s*%[sq]`),
		regexp.MustCompile(`(?i)\[concept\].*%[sq]`),
	}
	forbiddenSelectorNames = map[string]bool{
		"Content": true, "Args": true, "Text": true, "MemoryValue": true,
		"SummaryText": true, "Prompt": true, "Password": true, "Token": true,
		"APIKey": true, "Secret": true,
	}
)

// log_guard_test 静态守卫：server/internal 与 server/cmd 所有 .go（含测试）
// 不再使用标准库 log，也不把已知正文/凭据变量直接塞进日志调用。
func TestNoStdlibLogAndNoSensitiveLogArgs(t *testing.T) {
	roots := []string{filepath.Join("..", "..", "internal"), filepath.Join("..", "..", "cmd")}
	fset := token.NewFileSet()
	checked := 0
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			checked++
			f, perr := parser.ParseFile(fset, path, nil, 0)
			if perr != nil {
				t.Fatalf("parse %s: %v", path, perr)
			}
			for _, imp := range f.Imports {
				if imp.Path.Value == `"log"` {
					t.Errorf("%s 仍 import 标准库 log", path)
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && id.Name == "log" {
						t.Errorf("%s 仍使用 log.%s", path, x.Sel.Name)
					}
				case *ast.CallExpr:
					if !isLoggingCall(x) {
						return true
					}
					checkLoggingCall(t, path, x)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", root, err)
		}
	}
	if checked < 100 {
		t.Fatalf("只扫描到 %d 个 .go 文件，路径可能不对", checked)
	}
}

// isLoggingCall 判断调用是否形如 logging.L().Info / logging.S().Infof 等。
func isLoggingCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	inner, ok := sel.X.(*ast.CallExpr)
	if !ok {
		return false
	}
	innerSel, ok := inner.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := innerSel.X.(*ast.Ident)
	return ok && id.Name == "logging" && (innerSel.Sel.Name == "L" || innerSel.Sel.Name == "S")
}

func checkLoggingCall(t *testing.T, path string, call *ast.CallExpr) {
	t.Helper()
	if len(call.Args) == 0 {
		return
	}
	// 消息/格式串：第一参数或其 Sprintf 第一参数。
	if lit := messageLiteral(call.Args[0]); lit != "" {
		for _, re := range forbiddenMsgPatterns {
			if re.MatchString(lit) {
				t.Errorf("%s 日志消息命中禁止模式 %q: %q", path, re.String(), lit)
			}
		}
	}
	// zap 字段值：禁止直接传 Content/Args/Password/Token 等字段。
	ast.Inspect(call, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "zap" || len(c.Args) < 2 {
			return true
		}
		if !strings.HasPrefix(sel.Sel.Name, "String") && sel.Sel.Name != "Any" && sel.Sel.Name != "Reflect" {
			return true
		}
		if bad := forbiddenExprName(c.Args[1]); bad != "" {
			t.Errorf("%s 日志字段直接传入敏感/正文值 %s", path, bad)
		}
		return true
	})
}

func messageLiteral(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			if err == nil {
				return s
			}
		}
	case *ast.CallExpr:
		if sel, ok := e.Fun.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "fmt" && sel.Sel.Name == "Sprintf" && len(e.Args) > 0 {
				return messageLiteral(e.Args[0])
			}
		}
	}
	return ""
}

func forbiddenExprName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.SelectorExpr:
		if forbiddenSelectorNames[e.Sel.Name] {
			return e.Sel.Name
		}
	case *ast.Ident:
		if forbiddenSelectorNames[e.Name] {
			return e.Name
		}
	}
	return ""
}
