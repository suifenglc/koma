# AGENTS.md — Koma

Native Windows screenshot and annotation app (Go + MyGo Direct3D 11, `CGO_ENABLED=0`).

## Commands & Verification

```powershell
# Unit, headless UI, and static architecture invariant tests
$env:CGO_ENABLED="0"; go test -count=1 ./...
go tool mygo vet ./...

# Visual QA PNG previews / regenerate resources/icon.png
$env:KOMA_PREVIEW_DIR = ".\scratch\previews"; go test -count=1 -run TestKomaGlassworkAndToolbarClicks .
$env:KOMA_GEN_ICON = "1"; go test -run TestKomaGlassworkAndToolbarClicks .

# Build Koma.exe + installer (stop resident tray instance first or Koma.exe is locked)
Get-Process -Name Koma -ErrorAction SilentlyContinue | Stop-Process -Force
go tool mygo build
```

### Linux (Fedora 44 target, cross-compiled from Windows)

```powershell
# Cross-build: produces build/linux-amd64/{koma, koma-<version>-1.x86_64.rpm, koma-<version>-linux-amd64.tar.gz, install.sh, koma.desktop}
.\build-linux.ps1                 # amd64; -Arch arm64 for aarch64
```

- `internal/winapi/capture_linux.go` (`//go:build linux`) is the Linux desktop
  bridge: X11 via `scrot` + `xdotool` + `xrandr`, Wayland via `grim`. Both
  screenshot tools address a rect natively (`scrot -a X,Y,W,H`, `grim -g
  "x,y WxH"`), and every capture round-trips through a temp PNG that Koma
  decodes, so the returned image is already sized to the requested rect and the
  PNG's own dimensions are the source of truth. HDR capture and UIA-style
  element probing are Windows-only, so `ElementProber` returns nil there and
  `ScreenGrabber` reuses `CaptureRect`.
- Wayland geometry comes from the compositor's own query tool (`wlr-randr`,
  `swaymsg`, `hyprctl`, `weston-info`), cached briefly. None of those existing
  (GNOME's Mutter answers none), `probeBounds` captures once and reads the
  screen size from the PNG, so a single-monitor session works with only
  `grim`. Multi-output GNOME Wayland is limited to the probed monitor.
- Keep Linux free of cgo: no X11/GBM/Vulkan client libraries. Capture must go
  through the compositor's CLI tools so `CGO_ENABLED=0` holds.
- `mygo.json` `linux.depends.rpm` lists the runtime RPM requirements
  (`gtk3`, `glib2`, `cairo`, `gdk-pixbuf2`, `libnotify`, `xdotool`, `scrot`,
  `xorg-x11-utils`, `grim`, `wlr-randr`); `webview: false` because Koma never
  shows a web page. MyGo's Linux backend dlopens `libgdk-3.so.0`,
  `libgtk-3.so.0`, `libglib-2.0.so.0` and friends, so a missing GTK3 stack is
  the first thing to check when Koma cannot start on Fedora.

When changing UI, shaders, icons, or layout, inspect `KOMA_PREVIEW_DIR` PNGs (`Home`, `QQ overlay`, `100% fullscreen overlay`, `Studio`, `Scroll overlay`).

## Design & UX Discipline

- **Quiet optical instrument**: QQ截图-style zero-window-switching capture. Let layout explain itself; never add instructional banners, footer hint strips, or empty helper-text bars. Keep features focused (no decorative Beautify backdrops/frames, screen recording, cloud sync, or WebView).
- **Accessibility & motion**: Give every interactive control `.Role(ui.RoleButton).Label(...)` and concise `.Tooltip(...)`. Never animate keyboard-initiated actions; respect `ReduceMotion` and `ReduceTransparency`.
- **Solar Icons**: Pair `Line Duotone` (idle, `1.72` stroke) with `Bold Duotone` (active/pressed/CTA) via `ic.For(active || pressed)` + `.ContentTransition(ui.ContentTransition{})`. Use `.Active` on primary blue CTAs and the theme switcher.

## Non-Obvious Architecture Rules

*(Static AST & unit guards in `arch_invariants_test.go`, `internal/glasswork/invariants_test.go`, `internal/icons/icons_test.go`, and `internal/app/invariants_test.go` already enforce `CGO_ENABLED=0`, no `DragWindow`+`Clicked`/`RightClicked`, `SpringOptions` mixing, zero `Motion.Blur`, no `Fly: true` on `LensMatch`, no `VibrancyMica`, `Transparent: true` root clearing, glass border/rim rules, straight-alpha `AppIconPNG`, undo caps, version sync, and Markdown links.)*

- **Input isolation**: Keep overlay surfaces and floating toolbars as siblings inside root `ui.Box(c).Fill()` (never toolbar inside surface). Call `bar.Clicked()` on every floating glass bar to absorb stray clicks. Keep the Studio `DragWindow()` strip underneath the top glass capsules.
- **Fullscreen overlay toolbar**: Pass measured widths (`measuredMainW`, `measuredSubW`) into `ComputeToolbarLayout` and call `c.Invalidate()` on frame 0 when unmeasured so `完成` never clips off-screen.
- **Native window chrome & memory**: Call `a.SyncWindowTheme()` on new windows and theme toggles so Windows caption buttons keep contrast. Keep history as compressed `PNG []byte` (12 entries / 24 MiB cap), clear image/GPU bitmap refs on close/park, call `reclaimMemoryAsync()`, and back new release paths with `weak.Pointer` GC tests.
- **Headless UI tests**: Default interaction/layout `ui.Tester` tests to `ReduceMotion: true, ReduceTransparency: true` (avoids 20-frame CPU Kage shader stalls on CI) while preserving `TestLiquidGlassShadersRenderSmoke` and `TestGlassSelectClickKeyboardAndEscape`.

## Changelog (`CHANGELOG.md`)

Each `## <version>` section renders verbatim in Koma's compact `620x440` native update dialog and GitHub Releases. Write for everyday users deciding in 3 seconds:
- **Format**: 2–4 bullets, each `- **4~6 字短标题**：35~55 字大白话` (1–2 short sentences, no semicolons, no `—`/`–`).
- **Outcomes only**: State user-visible capabilities or fixed symptoms, never internal APIs, shaders, GC, or root causes. Mention at most one primary trigger per feature. Diff against the previous release only; never rewrite published versions.

<!-- >>> demo-cli 每轮收尾约定 >>> -->

## 每轮开发收尾（由「令牌管理软件」生成，请勿手工改写本节）

本目录已在软件里登记为仓库 #12（koma）。软件**不监听聊天内容、不监听文件变动、也不知道任务何时结束**，所以「本轮做完了」必须由你显式声明一次，界面才会出现待审核任务并弹右下角通知。当前全局为「审核后推送」。

> **隐私约定**：本节刻意不写入任何本机绝对路径（ python / 脚本 / 仓库目录）。本文件会随 git 提交推到远端，写进去会泄露本机用户名和目录结构。按下列入口上报即可。

### 入口 A：TCP（推荐，软件需已启动）

向 `127.0.0.1:9101` 发一行 JSON（NDJSON，换行结尾），只需仓库编号、不含任何路径：

```json
{"id": "a1", "cmd": "git.dev_done", "repo_id": 12, "summary": "本轮改动摘要"}
```

**软件没开时端口不通，入口 A 会失败**。这时不要跳过上报、也不要自己 push，直接改用入口 B；任务会照样写进本地队列。

### 入口 B：命令行（软件没开也能入队）

在软件「仓库管理 → 收尾约定」面板点**复制命令**，拿到本机专用命令行粘到终端执行。该命令含本机绝对路径，但只进剪贴板、**不写进本文件**，避免随仓库推到远端。

软件没启动时这条命令直连本地数据库入队，**任务不会丢**：下次打开软件，右下角会自动补弹「启动提醒」、侧栏出现角标、托盘弹一次气泡，在「推送审核」页人工通过后才会提交并推送。

**成功回执**：`已入队 #7，等待人工在「推送审核」页处理（本命令不等待）`。
看到它就**立刻结束本轮**：不要轮询、不要重复执行、不要自己 `git push` 或 `--push`。人工点「通过」后，软件才会生成 README、追加 CHANGELOG 并提交推送。

### 换电脑 / 仓库被克隆到别处

本文件不含本机路径，换机器后照样可读。到软件项目根目录执行跨机器通用写法：

```bash
python tools/agent_bridge.py --dev-done --repo . --summary "本轮改动摘要"
```

`--repo .` 会自动向上匹配软件里已登记的仓库目录，**不要写死仓库编号**（编号是本机数据库专属）。或者在软件「仓库管理 → 收尾约定」里重新生成一次。

### 硬性边界

- 不要绕过审核直接 `git push` / `--push`，除非用户明确说「直接推送」。
- 不要提交 `.env*`、`*.local.json`、`*.db`、私钥、日志、含令牌明文的上下文。
- 不要把本机绝对路径写进约定文件；需要时从软件界面复制命令。
- 不要在命令、提交信息、上下文里写令牌明文；凭据由系统凭据管理器提供。
- 若返回「被拦截的敏感文件」，先处理这些文件再重报，不要强行绕过。

<!-- <<< demo-cli 每轮收尾约定 <<< -->
