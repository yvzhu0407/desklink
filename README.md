# DeskLink

轻量级局域网跨系统工作站合并工具（macOS & Windows）：**纯原生单二进制（~7MB，零 Qt / OpenSSL 外部依赖）**，将一套键鼠剪贴板、自由多屏排列、`localhost` 开发端口桥接与 `Downloads` 下载目录双向同步合为一体。

---

## 核心特性

- **真实比例 2D 自由多屏排列**
  - 自动探测主机全部物理显示器（支持 Mac 内置屏 + 外接多屏组合）与客户端真实分辨率（Per-Monitor DPI v2），按真实屏幕比例渲染。
  - 支持沿任意屏幕边缘、悬挑区及 L 型转角**无级连续磁吸拖动**（内置屏幕重叠碰撞剔除、对齐辅助线、双击居中对齐与高亮跨屏穿行边），松手 **0ms 实时热生效**，无需断开重连。
- **纯原生跨屏键鼠、剪贴板与 Mac 键位映射**
  - **macOS 主机端**：独立实时线程 `CGEventTap` + `CGAssociateMouseAndMouseCursorPosition` 硬件解耦 + 全桌面/全屏透明光标屏障，彻底解决多桌面（Spaces）与全屏应用下的边界双鼠标残留；支持触控板高精度像素级平滑滚动。
  - **Windows 客户端**：纯 Win32 `SendInput` 绝对虚拟桌面注入，断连自动释放全部按键/鼠标状态防卡键。
  - **Mac 键位习惯映射**：默认将跨屏时的 `⌘` 映射为 Windows `Ctrl`、`⌥` 映射为 `Alt`、`^` 映射为 `Win`（可在设置中一键开关）。
  - **双向剪贴板**：基于 SHA-256 防回环的跨系统文本剪贴板自动同步。
- **Clash 节点风格 `localhost` 端口转发**
  - 内核级监听端口扫描（macOS `<libproc.h>` / Windows `GetExtendedTcpTable`），自动过滤系统进程噪音。
  - 主机端点击端口卡片即可共享并置顶高亮，客户端自动在本机绑定 `127.0.0.1:<port>`，直接通过 `http://localhost:<port>` 访问主机前后端服务，支持客户端单节点独立断开/重连。
- **`Downloads` 下载目录默认联动同步**
  - 与主共享开关默认联动：开启共享时记录基线快照（不搬运历史旧文件），此后任一端新下载完成的文件自动双向同步至对端 `Downloads` 目录，自动忽略 `.crdownload` / `.part` / `.tmp` 等临时文件。
- **后台常驻与托盘交互**
  - **macOS**：点击左上角红叉隐藏窗口保持后台运行，点击 Dock 图标重新唤起，`Cmd + Q` 或设置页「退出程序」完全退出。
  - **Windows**：内置系统托盘图标与单实例唤醒；点击右上角关闭按钮自动最小化驻留系统托盘（左键单击托盘图标或再次双击桌面快捷方式恢复主界面，右键托盘菜单可打开或退出）。

---

## 目录结构

```text
desklink/
├── build.sh                     # 一键构建双端产物（macOS .app + Windows .exe）
├── cmd/desklink/                # 程序入口、本地 UI HTTP/SSE 服务与静态资源嵌入
├── internal/
│   ├── config/                  # 原子 JSON 配置存储（首次启动支持从旧 Deskflow 配置自动迁移）
│   ├── layout/                  # 多显示器 2D 连续边缘吸附与跨屏穿行几何计算
│   ├── kvm/                     # TCP_NODELAY 二进制实时键鼠/剪贴板协议、键位映射与平台原生实现
│   ├── bridge/                  # HTTP Hijack 零拷贝 TCP 端口隧道与 SSE 节点同步
│   ├── syncer/                  # 基线感知的 Downloads 目录双向防环同步
│   ├── portscan/                # macOS / Windows 原生监听端口扫描
│   └── syswin/                  # macOS WKWebView 与 Windows WebView2 + 系统托盘窗口管理
└── web/                         # Vue 3 + TypeScript + Vite 单文件前端界面
```

---

## 构建方式

环境要求：macOS（Apple Silicon）、Go `1.22+`、`pnpm`。在项目根目录执行：

```bash
./build.sh
```

约 1~2 秒即可在 `dist/` 下同时生成双端独立产物：
- `dist/DeskLink.app`：macOS 原生应用包（约 7.2 MB）
- `dist/desklink.exe`：Windows 64 位单文件原生程序（约 7.9 MB，交叉编译无需 Windows 编译环境）

支持无界面后台模式运行：

```bash
./DeskLink --headless
```

---

## 安装与使用

1. **macOS（主机 Server）**
   - 将 `dist/DeskLink.app` 放入 `/Applications/DeskLink.app` 并启动。
   - 首次启动需在 `系统设置 -> 隐私与安全性 -> 辅助功能` 中开启 **DeskLink**（也可点击界面右上角「授权辅助功能」），授权后 1 秒内自动生效，无需重启。
   - **本地紧急逃生快捷键**：跨屏控制远端时，按 `Ctrl + Option + Cmd + Esc` 可随时强制切回本机光标。
2. **Windows（客户端 Client）**
   - 直接运行 `desklink.exe`（依赖系统自带 Edge WebView2 Runtime，Win10/Win11 默认已内置）。
   - 在「设置」中选择 `客户端 (Client)` 并填入 Mac 主机局域网 IP 保存即可自动连接。
   - 关闭窗口后程序驻留在右下角系统托盘（Win11 若默认折叠在 `^` 托盘展开栏内，可将其拖出固定到任务栏）。

---

## 端口与配置

| 项目 | 默认值 / 路径 | 说明 |
| :--- | :--- | :--- |
| KVM 实时流端口 | `TCP 24800` | `TCP_NODELAY` 二进制键鼠、剪贴板与延迟探测流 |
| 桥接控制与隧道端口 | `TCP 24801` | 端口转发隧道、SSE 状态推送与 `Downloads` 文件同步 |
| macOS 配置文件 | `~/Library/Application Support/DeskLink/config.json` | 自动持久化角色、屏幕排列与键位配置 |
| Windows 配置文件 | `%APPDATA%\DeskLink\config.json` | 自动持久化主机 IP 与本地配置 |
