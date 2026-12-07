package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func walkRepoGoFiles(t *testing.T, includeTests bool, fn func(path string, fset *token.FileSet, file *ast.File)) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "build", ".mygo", "scratch", "...":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if !includeTests && strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		fn(path, fset, f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk repo: %v", err)
	}
}

// TestNoCGOImports enforces Koma's pure-Go (CGO_ENABLED=0) constraint across the repo.
func TestNoCGOImports(t *testing.T) {
	walkRepoGoFiles(t, true, func(path string, _ *token.FileSet, file *ast.File) {
		for _, imp := range file.Imports {
			if imp.Path != nil && imp.Path.Value == `"C"` {
				t.Errorf("%s imports \"C\"; Koma must remain pure Go (CGO_ENABLED=0)", path)
			}
		}
	})
}

// TestNoDragWindowClickableConflict enforces that no element calls both .DragWindow()
// and .Clicked()/.RightClicked(). In MyGo, Clicked/RightClicked sets flagClickable,
// which disables DragWindow's native window drag check.
func TestNoDragWindowClickableConflict(t *testing.T) {
	walkRepoGoFiles(t, false, func(path string, fset *token.FileSet, file *ast.File) {
		// 1. Check fluent call chains (e.g., ui.Box(c).DragWindow().RightClicked())
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var hasDrag, hasClick bool
			cur := ast.Expr(call)
			for {
				c, ok := cur.(*ast.CallExpr)
				if !ok {
					break
				}
				sel, ok := c.Fun.(*ast.SelectorExpr)
				if !ok {
					break
				}
				switch sel.Sel.Name {
				case "DragWindow":
					hasDrag = true
				case "Clicked", "RightClicked":
					hasClick = true
				}
				cur = sel.X
			}
			if hasDrag && hasClick {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d calls both DragWindow() and Clicked()/RightClicked() in one chain; handle right-click in HandleInput instead", pos.Filename, pos.Line)
			}
			return true
		})

		// 2. Check per-function identifier bindings (e.g., card := ui.Box(...).DragWindow(); card.RightClicked())
		for _, decl := range file.Decls {
			fnDecl, ok := decl.(*ast.FuncDecl)
			if !ok || fnDecl.Body == nil {
				continue
			}
			dragVars := map[string]token.Pos{}
			clickVars := map[string]token.Pos{}
			ast.Inspect(fnDecl.Body, func(n ast.Node) bool {
				switch s := n.(type) {
				case *ast.AssignStmt:
					for i, rhs := range s.Rhs {
						if i >= len(s.Lhs) {
							continue
						}
						ident, ok := s.Lhs[i].(*ast.Ident)
						if !ok {
							continue
						}
						if chainCallsMethod(rhs, "DragWindow") {
							dragVars[ident.Name] = ident.Pos()
						}
					}
				case *ast.CallExpr:
					if sel, ok := s.Fun.(*ast.SelectorExpr); ok {
						if root := chainRootIdent(sel.X); root != "" {
							switch sel.Sel.Name {
							case "DragWindow":
								dragVars[root] = sel.Pos()
							case "Clicked", "RightClicked":
								clickVars[root] = sel.Pos()
							}
						}
					}
				}
				return true
			})
			for name, dPos := range dragVars {
				if cPos, conflict := clickVars[name]; conflict {
					dp := fset.Position(dPos)
					cp := fset.Position(cPos)
					t.Errorf("%s:%d variable %q uses DragWindow() and also calls Clicked()/RightClicked() at line %d", dp.Filename, dp.Line, name, cp.Line)
				}
			}
		}
	})
}

func chainCallsMethod(e ast.Expr, method string) bool {
	for {
		c, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := c.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		if sel.Sel.Name == method {
			return true
		}
		e = sel.X
	}
}

func chainRootIdent(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x.Name
		case *ast.CallExpr:
			sel, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return ""
			}
			e = sel.X
		default:
			return ""
		}
	}
}

func typeNameOfComposite(lit *ast.CompositeLit) string {
	switch t := lit.Type.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return t.Sel.Name
	default:
		return ""
	}
}

// TestSpringOptionsNeverMixDurationAndPhysics prevents MyGo runtime panics when a
// ui.SpringOptions literal specifies both Duration/Bounce and Mass/Stiffness/Damping.
func TestSpringOptionsNeverMixDurationAndPhysics(t *testing.T) {
	walkRepoGoFiles(t, true, func(_ string, fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || typeNameOfComposite(lit) != "SpringOptions" {
				return true
			}
			var hasDurationStyle, hasPhysicsStyle bool
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				k, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				switch k.Name {
				case "Duration", "Bounce":
					hasDurationStyle = true
				case "Mass", "Stiffness", "Damping":
					hasPhysicsStyle = true
				}
			}
			if hasDurationStyle && hasPhysicsStyle {
				pos := fset.Position(lit.Pos())
				t.Errorf("%s:%d ui.SpringOptions mixes Duration/Bounce with Mass/Stiffness/Damping (MyGo panics at runtime)", pos.Filename, pos.Line)
			}
			return true
		})
	})
}

// TestNoMotionBlurOnGlassTransitions prevents Windows D3D11 backdrop flicker caused by
// setting Blur > 0 inside ui.Motion Enter/Exit on BackdropBlur shader elements.
func TestNoMotionBlurOnGlassTransitions(t *testing.T) {
	walkRepoGoFiles(t, false, func(_ string, fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || typeNameOfComposite(lit) != "Motion" {
				return true
			}
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				k, ok := kv.Key.(*ast.Ident)
				if !ok || k.Name != "Blur" {
					continue
				}
				if bl, ok := kv.Value.(*ast.BasicLit); ok {
					if v, err := strconv.ParseFloat(bl.Value, 64); err == nil && v == 0 {
						continue
					}
				}
				pos := fset.Position(kv.Pos())
				t.Errorf("%s:%d ui.Motion sets non-zero Blur (causes D3D11 BackdropBlur flicker)", pos.Filename, pos.Line)
			}
			return true
		})
	})
}

// TestNoFlyOnSlidingLensTransitions ensures sliding selection lenses omit Fly: true
// so they never hoist above sibling icons during flight.
func TestNoFlyOnSlidingLensTransitions(t *testing.T) {
	walkRepoGoFiles(t, false, func(_ string, fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || typeNameOfComposite(lit) != "ElementTransition" {
				return true
			}
			var isLensMatch, hasFlyTrue bool
			for _, elt := range lit.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				k, ok := kv.Key.(*ast.Ident)
				if !ok {
					continue
				}
				if k.Name == "Match" {
					if mLit, ok := kv.Value.(*ast.CompositeLit); ok && typeNameOfComposite(mLit) == "LensMatch" {
						isLensMatch = true
					}
				}
				if k.Name == "Fly" {
					if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "true" {
						hasFlyTrue = true
					}
				}
			}
			if isLensMatch && hasFlyTrue {
				pos := fset.Position(lit.Pos())
				t.Errorf("%s:%d LensMatch ElementTransition sets Fly: true (hoists lens over sibling icons)", pos.Filename, pos.Line)
			}
			return true
		})
	})
}

// TestNoVibrancyMicaUsage prevents combining VibrancyMica with Koma's full-bleed custom painted surfaces.
func TestNoVibrancyMicaUsage(t *testing.T) {
	walkRepoGoFiles(t, false, func(_ string, fset *token.FileSet, file *ast.File) {
		ast.Inspect(file, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && id.Name == "VibrancyMica" {
				pos := fset.Position(id.Pos())
				t.Errorf("%s:%d uses VibrancyMica; do not combine with custom full-bleed painted backgrounds", pos.Filename, pos.Line)
			}
			return true
		})
	})
}

// TestTransparentWindowsClearRootBackground enforces that every mygo.WindowOptions with
// Transparent: true has a view function that clears c.Root().Background(ui.Transparent)
// after calling c.SetTheme(...).
func TestTransparentWindowsClearRootBackground(t *testing.T) {
	type transparentViewRef struct {
		pkgDir   string
		pos      token.Position
		recvType string // empty if package-level func
		viewName string
	}
	var refs []transparentViewRef

	walkRepoGoFiles(t, false, func(path string, fset *token.FileSet, file *ast.File) {
		pkgDir := filepath.Dir(path)
		for _, decl := range file.Decls {
			fnDecl, ok := decl.(*ast.FuncDecl)
			if !ok || fnDecl.Body == nil {
				continue
			}
			var enclosingRecvIdent, enclosingRecvType string
			if fnDecl.Recv != nil && len(fnDecl.Recv.List) > 0 {
				if len(fnDecl.Recv.List[0].Names) > 0 {
					enclosingRecvIdent = fnDecl.Recv.List[0].Names[0].Name
				}
				enclosingRecvType = exprTypeName(fnDecl.Recv.List[0].Type)
			}

			ast.Inspect(fnDecl.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok || typeNameOfComposite(lit) != "WindowOptions" {
					return true
				}
				var isTransparent bool
				var recvType, viewName string
				for _, elt := range lit.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					k, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					if k.Name == "Transparent" {
						if id, ok := kv.Value.(*ast.Ident); ok && id.Name == "true" {
							isTransparent = true
						}
					}
					if k.Name == "Content" {
						if call, ok := kv.Value.(*ast.CallExpr); ok && len(call.Args) == 1 {
							switch arg := call.Args[0].(type) {
							case *ast.SelectorExpr:
								viewName = arg.Sel.Name
								if xid, ok := arg.X.(*ast.Ident); ok && xid.Name == enclosingRecvIdent {
									recvType = enclosingRecvType
								}
							case *ast.Ident:
								viewName = arg.Name
							}
						}
					}
				}
				if isTransparent {
					refs = append(refs, transparentViewRef{
						pkgDir:   pkgDir,
						pos:      fset.Position(lit.Pos()),
						recvType: recvType,
						viewName: viewName,
					})
				}
				return true
			})
		}
	})

	if len(refs) == 0 {
		t.Fatalf("expected at least one Transparent: true WindowOptions in codebase")
	}

	for _, ref := range refs {
		if ref.viewName == "" {
			t.Errorf("%s:%d Transparent: true window has unrecognized Content view expression", ref.pos.Filename, ref.pos.Line)
			continue
		}
		matched := 0
		walkRepoGoFiles(t, false, func(path string, fset *token.FileSet, file *ast.File) {
			if filepath.Dir(path) != ref.pkgDir {
				return
			}
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil || fn.Name.Name != ref.viewName {
					continue
				}
				if !takesUIContext(fn) {
					continue
				}
				var fnRecvType string
				if fn.Recv != nil && len(fn.Recv.List) > 0 {
					fnRecvType = exprTypeName(fn.Recv.List[0].Type)
				}
				if ref.recvType != "" && fnRecvType != ref.recvType {
					continue
				}
				matched++
				var lastSetTheme token.Pos
				var clearBgPos token.Pos
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					if sel.Sel.Name == "SetTheme" {
						if call.Pos() > lastSetTheme {
							lastSetTheme = call.Pos()
						}
					}
					if sel.Sel.Name == "Background" && len(call.Args) == 1 {
						if isTransparentIdent(call.Args[0]) && isRootCall(sel.X) {
							if call.Pos() > clearBgPos {
								clearBgPos = call.Pos()
							}
						}
					}
					return true
				})
				if clearBgPos == token.NoPos {
					p := fset.Position(fn.Pos())
					t.Errorf("%s:%d view %q (used by Transparent window at %s:%d) must call c.Root().Background(ui.Transparent)", p.Filename, p.Line, ref.viewName, ref.pos.Filename, ref.pos.Line)
				} else if lastSetTheme != token.NoPos && clearBgPos < lastSetTheme {
					p := fset.Position(clearBgPos)
					t.Errorf("%s:%d view %q clears root background BEFORE c.SetTheme; must clear AFTER c.SetTheme", p.Filename, p.Line, ref.viewName)
				}
			}
		})
		if matched == 0 {
			t.Errorf("%s:%d could not locate view function %q (recv=%q) taking *ui.Context", ref.pos.Filename, ref.pos.Line, ref.viewName, ref.recvType)
		}
	}
}

func exprTypeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return exprTypeName(t.X)
	case *ast.Ident:
		return t.Name
	default:
		return ""
	}
}

func takesUIContext(fn *ast.FuncDecl) bool {
	if fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	star, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Context"
}

func isRootCall(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Root"
}

func isTransparentIdent(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Transparent"
}

// TestVersionSyncAcrossMyGoJSONUpdaterAndChangelog guarantees mygo.json,
// internal/app/updater.go defaultAppVersion, and CHANGELOG.md stay in sync.
func TestVersionSyncAcrossMyGoJSONUpdaterAndChangelog(t *testing.T) {
	raw, err := os.ReadFile("mygo.json")
	if err != nil {
		t.Fatalf("read mygo.json: %v", err)
	}
	var cfg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("parse mygo.json: %v", err)
	}
	if cfg.Version == "" {
		t.Fatalf("mygo.json version is empty")
	}

	updaterSrc, err := os.ReadFile(filepath.Join("internal", "app", "updater.go"))
	if err != nil {
		t.Fatalf("read updater.go: %v", err)
	}
	wantConst := `defaultAppVersion = "` + cfg.Version + `"`
	if !strings.Contains(string(updaterSrc), wantConst) {
		t.Errorf("internal/app/updater.go missing %s (out of sync with mygo.json)", wantConst)
	}

	changelog, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}
	wantHeader := "## " + cfg.Version
	if !strings.Contains(string(changelog), wantHeader) {
		t.Errorf("CHANGELOG.md missing section %q for current mygo.json version", wantHeader)
	}
}

// TestChangelogLatestSectionFormat enforces structural formatting rules for the latest
// release section embedded in Koma's native update dialog.
func TestChangelogLatestSectionFormat(t *testing.T) {
	raw, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		t.Fatalf("read CHANGELOG.md: %v", err)
	}
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	inLatest := false
	bulletCount := 0
	for i, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if inLatest {
				break
			}
			inLatest = true
			continue
		}
		if !inLatest {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.ContainsAny(trimmed, "—–") {
			t.Errorf("CHANGELOG.md:%d contains em-dash or en-dash in latest release notes: %q", i+1, trimmed)
		}
		if strings.HasPrefix(trimmed, "- ") {
			bulletCount++
			if !strings.HasPrefix(trimmed, "- **") || !strings.Contains(trimmed, "**：") {
				t.Errorf("CHANGELOG.md:%d latest bullet must use '- **短标题**：内容' format: %q", i+1, trimmed)
			}
		}
	}
	if bulletCount == 0 {
		t.Fatalf("CHANGELOG.md latest section has no bullet items")
	}
}

var (
	mdLinkRe  = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)`)
	htmlSrcRe = regexp.MustCompile(`(?:src|href)="([^"]+)"`)
)

// TestMarkdownRelativeLinksResolve ensures no tracked Markdown file has broken relative links or image paths.
func TestMarkdownRelativeLinksResolve(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "build", ".mygo", "scratch", "...":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(path), ".md") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		dir := filepath.Dir(path)
		inFence := false
		for lineNo, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "```") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			checkTarget := func(target string) {
				if target == "" ||
					strings.HasPrefix(target, "http://") ||
					strings.HasPrefix(target, "https://") ||
					strings.HasPrefix(target, "mailto:") ||
					strings.HasPrefix(target, "#") {
					return
				}
				clean := target
				if idx := strings.IndexByte(clean, '#'); idx >= 0 {
					clean = clean[:idx]
				}
				if clean == "" {
					return
				}
				resolved := filepath.Join(dir, filepath.FromSlash(clean))
				if _, statErr := os.Stat(resolved); statErr != nil {
					t.Errorf("%s:%d broken relative link %q (resolved to %s)", path, lineNo+1, target, resolved)
				}
			}
			for _, m := range mdLinkRe.FindAllStringSubmatch(line, -1) {
				checkTarget(m[1])
			}
			for _, m := range htmlSrcRe.FindAllStringSubmatch(line, -1) {
				checkTarget(m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk markdown files: %v", err)
	}
}
