<p align="center">
  <img src="resources/icon.png" width="88" height="88" alt="Koma icon" />
</p>

<h1 align="center">Koma</h1>

<p align="center">
  <strong>一帧清光，恰如其分。</strong><br/>
  <em>Frame the moment, effortlessly.</em>
</p>

<p align="center">
  <a href="https://github.com/Kutius/koma/releases"><img src="https://img.shields.io/github/v/release/Kutius/koma?style=flat-square&color=1E62F0" alt="Release" /></a>
  <img src="https://img.shields.io/badge/Platform-Windows%2010%2F11%20%7C%20Linux-18181B?style=flat-square" alt="Platform" />
  <img src="https://img.shields.io/badge/Go-1.27%2B%20%7C%20Direct3D%2011-2667F5?style=flat-square" alt="Go" />
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-3F3F46?style=flat-square" alt="License" /></a>
</p>

---

市面上优秀的截图工具已经很多了。做 **Koma**（源自影像中的「コマ」，意为一帧、一格）的初衷其实很简单：只是想在 Windows 上复刻一个像 **QQ 截图** 那样顺手、不用切来切去的原位截图工具，同时尽量把它做得**轻量、好看**。

基于纯 Go 与 **MyGo**（Direct3D 11 原生渲染，零 CGO、零 WebView/Electron），安装包约 6 MB（便携版单文件约 19 MB），常驻托盘低内存占用。

<p align="center">
  <img src="docs/images/cover.png" alt="Koma Cover" width="100%" />
</p>

## 预览

| 原位截图与标注 | 原位实况文字（Live Text OCR） |
| :---: | :---: |
| ![原位截图与标注](docs/images/overlay-light.png) | ![原位实况文字](docs/images/overlay-ocr.png) |
| **极简主界面（浅色）** | **极简主界面（深色）** |
| ![极简主界面浅色](docs/images/home.png) | ![极简主界面深色](docs/images/home-dark.png) |

## 特性

### 核心功能

- **原位截图与标注**：冻结多屏画面并自动吸附窗口与内部控件，支持纯净圆角窗口截图与自动离线识别二维码；框选、标注、打字、取色与像素测距都在当前屏幕完成，双击即复制退出。
- **滚动长截图**：支持手动滚轮或自动滚动拼接，剔除固定顶栏、底栏与滚动条，右侧实时预览长图。
- **桌面悬浮贴图**：将截图或剪贴板图像钉在桌面最顶层方便对照，支持无级缩放、调节透明度、旋转翻转与鼠标穿透。
- **原位实况文字与双引擎 OCR**：按 `Ctrl+Shift+O` 框选后即可在原图直接划词复制，默认调用增强后的系统原生 OCR，也可按需下载本地 PP-OCRv6 模型，高精度识别中英混排与代码。
- **本地智能打码**：提供晶格、模糊、像素、遮盖 4 种样式，可离线识别并一键遮挡密钥、手机号、邮箱等敏感信息，也支持点词打码。

### 原生体验

- **HDR 屏幕保真**：自动适配 HDR 显示器色调映射，开启 HDR 截图不再泛白过曝，支持直接导出无损 16-bit HDR PNG。
- **光学竖纹与 Liquid Glass 界面**：GPU 着色器实时呈现竖纹折射光影、磨砂液态玻璃工具栏、背景自适应对比度与弹簧微动效，支持浅色、深色与跟随系统主题，统一高对比度钴蓝强调色。
- **低内存常驻**：历史截图采用压缩存储，关闭截图遮罩或贴图后立即释放内存与显存，闲置 OCR 模型 60 秒自动卸载。

## 下载与安装

前往 [Releases](https://github.com/Kutius/koma/releases) 下载：
- `Koma.exe`：单文件便携版，双击即用
- `koma-setup-<version>-amd64.exe`：Windows 安装程序（支持应用内自动更新）

### Linux（Fedora 44 / RHEL 系）

- `koma-<version>-1.x86_64.rpm`：`sudo dnf install ./koma-<version>-1.x86_64.rpm`
- `koma-<version>-linux-<arch>.tar.gz`：解压后运行 `./install.sh`，安装到 `~/.local`

运行 Koma 需要桌面 GTK3 库（`gtk3`、`glib2`、`cairo`、`gdk-pixbuf2`），RPM 安装包已一并声明；用免安装压缩包则需 `sudo dnf install gtk3 glib2 cairo gdk-pixbuf2`。

截图能力依赖的运行时工具（RPM 包已声明，首次运行若缺失请补装）：

| 会话类型 | 需要的工具 | Fedora 补装命令 |
| :--- | :--- | :--- |
| X11 | `scrot`、`xdotool`、`xrandr` | `sudo dnf install scrot xdotool xorg-x11-utils` |
| Wayland | `grim`；多显示器再加 `wlr-randr` | `sudo dnf install grim wlr-randr` |

- Wayland 下 Koma 只依赖 `grim`：显示器尺寸由合成器自己的查询工具给出（`wlr-randr` / `swaymsg` / `hyprctl` / `weston-info`），四者都缺席时 Koma 会截一张图自己量出尺寸，所以 GNOME 单屏会话装好 `grim` 就能用。显示缩放不是 100% 时，Koma 从 GNOME 的 `~/.config/monitors.xml` 读缩放系数，让覆盖层窗口落在正确的逻辑尺寸上。
- 窗口级吸附（`ListVisibleWindows`）在 X11 下用 `xdotool` 枚举；Wayland 受协议限制无法枚举任意窗口矩形，Koma 会自动降级为整屏框选。
- 滚动长截图需要向合成器发送滚轮事件，仅 X11 会话可用。

## 快捷键

全局快捷键、默认保存目录、导出格式（PNG / JPEG）与静默快速保存均可在设置中自定义。

| 快捷键 | 功能 |
| :--- | :--- |
| `Ctrl+Shift+A` | 区域截图（原位标注） |
| `Ctrl+Shift+L` | 滚动长截图 |
| `Ctrl+Shift+O` | 文字识别（框选直达） |
| `Ctrl+Shift+S` | 全屏截图 |
| `Ctrl+Shift+D` | 3 秒延时截图 |
| `Ctrl+Shift+P` | 贴图剪贴板内容 |
| `双击选区` / `Enter` / `Ctrl+T` | 完成并复制到剪贴板 / 贴图到桌面 |
| `E` / `L` / `Shift+O`（选区后） | 转入工作台编辑 / 进入滚动长截图 / 原地提取文字 |
| `↑ ↓ ← →` / `Shift+方向键` | 选区或标注 1px 微调 / 调边 |
| `右键单击` | 重新框选 / 退出截图 |
| `Tab` / `滚轮`（窗口吸附时） | 深入选取窗口内部控件 / 返回上层窗口 |
| `W`（窗口吸附时） | 切换圆角 / 圆角投影 / 直角窗口样式 |
| `Space` / `Shift` / `C` / `M` | 切换窗口吸附 / 切换取色格式（HEX、RGB、HSL）/ 复制色值 / 像素测距 |
| `R` `O` `A` `P` `H` | 矩形 / 椭圆 / 箭头 / 画笔 / 荧光笔 |
| `X` `B` `S` `T` `N` | 马赛克 / 高斯模糊 / 聚光灯 / 原地文字 / 序号 |
| `Shift+X` / `[` `]` | 智能打码 / 调节字号、线宽与打码粒度 |

## 开发与构建

环境要求：Go 1.27+（零 CGO，可直接交叉编译）。

```powershell
# 运行单元测试与界面回归测试
go test -v ./...

# 停止托盘常驻进程并构建 Koma.exe 与安装包
Get-Process -Name Koma -ErrorAction SilentlyContinue | Stop-Process -Force
go tool mygo build

# 交叉构建 Linux（Fedora 44）：RPM + tar.gz + install.sh
.\build-linux.ps1                 # -Arch arm64 可构建 aarch64
```

构建产物位于 `build/<os>-<arch>/`：
- Windows：`Koma.exe`（便携版）、`koma-setup-<version>-amd64.exe`（安装程序）
- Linux：`koma`（便携二进制）、`koma-<version>-1.x86_64.rpm`、`koma-<version>-linux-amd64.tar.gz`、`install.sh`

## 致谢

- 原生 UI 框架：[MyGo](https://github.com/egoist/mygo)
- 界面图标：[Solar Icons](https://icon-sets.iconify.design/solar/)（CC BY 4.0）
- 光学玻璃着色器与动效灵感：[liquid-glass](https://github.com/bilalgursen/liquid-glass)、[glasswork](https://github.com/kubai087/glasswork)
- 本地高精度 OCR 模型与推理引擎：[RapidOCR](https://github.com/RapidAI/RapidOCR)（PP-OCRv6）、[ONNX Runtime](https://github.com/microsoft/onnxruntime)

## License

[MIT](LICENSE)

## Star History

[![Star History Chart](https://api.star-history.com/chart?repos=kutius/koma&type=date&legend=bottom-right)](https://www.star-history.com/?repos=kutius%2Fkoma&type=date&legend=bottom-right)
