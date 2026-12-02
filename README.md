<h1 align="center">
  Tokgon
</h1>

<p align="center">
  <strong>Ứng dụng mô hình quyết định (<a href="https://developers.cloudflare.com/workers-ai/concepts/decision-models/">Cloudflare Clef</a> &amp; <a href="https://typesafe.ai">TypeSafe Jev</a>) vào quy trình làm việc hàng ngày cùng AI Agent</strong>
</p>

<p align="center">
  <strong>🇻🇳 Tiếng Việt</strong> · <a href="README.en.md">🇬🇧 English</a> · <a href="README.zh-CN.md">🇨🇳 简体中文</a> · <a href="https://truongqv12.github.io/tokgon/">🌐 Trang chủ &amp; Sơ đồ tương tác</a>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/license-MIT-0d9488?style=flat-square" alt="License: MIT" />
  <img src="https://img.shields.io/badge/Decision%20Models-Cloudflare%20Clef%20%2B%20TypeSafe%20Jev-f97316?style=flat-square" alt="Cloudflare Clef + TypeSafe Jev" />
  <img src="https://img.shields.io/badge/Go-CGO__ENABLED%3D0%20Static-2563eb?style=flat-square&logo=go&logoColor=white" alt="Static Go Binary" />
  <img src="https://img.shields.io/badge/OS-Linux%20%7C%20CentOS%20%7C%20macOS%20%7C%20Windows-4f46e5?style=flat-square" alt="Supported OS" />
  <img src="https://img.shields.io/badge/Idle%20RAM-0%20MB%20(Zero%20Daemon)-16a34a?style=flat-square" alt="0 MB Idle RAM" />
</p>

<p align="center">
  <strong>Tokgon</strong> là công cụ mã nguồn mở đóng gói trong <strong>1 file thực thi tĩnh duy nhất</strong>, giúp kết nối dòng mô hình chuyên ra quyết định nhanh (<strong>Cloudflare Clef</strong> và <strong>TypeSafe Jev</strong>) với các AI Agent như Claude Code, Google Antigravity, OpenAI Codex CLI, Cursor và OpenCode. Nhờ đặt Clef và Jev đúng vai trò sàng lọc dữ liệu và chấm xác suất trước khi đưa vào mô hình chính, việc <strong>giảm 62%–91% lượng token thừa và giữ ổn định ~92,4% Prompt Cache</strong> diễn ra hoàn toàn tự nhiên mà không cần chặn lệnh terminal.
</p>

<p align="center">
  <img src="docs/assets/terminal-demo.gif" alt="Chạy thực tế tokgon doctor, tokgon bench savings và tokgon audit" width="980" />
</p>

<p align="center">
  🎬 <a href="https://truongqv12.github.io/tokgon/"><strong>Xem Video Giới Thiệu &amp; Đối Chứng Thực Tế (1080p Tiếng Việt)</strong></a> · <a href="docs/assets/tokgon-launch.mp4">Tải trực tiếp MP4</a>
</p>

---

## Điểm Mạnh Của Clef &amp; Jev — Và Vì Sao Cần Áp Dụng Đúng Cách

Các mô hình ngôn ngữ lớn (Claude, Gemini, GPT) rất giỏi suy luận sâu và viết nội dung, nhưng lại tốn kém và dễ loãng ngữ cảnh nếu phải đọc hàng nghìn dòng log lặp lại hoặc mở thử hàng chục file chỉ để tìm vài dòng liên quan.

Ngược lại, **Cloudflare Clef** và **TypeSafe Jev** là dòng **Decision Models (System-1)** được thiết kế chuyên biệt cho 3 kiểu đánh giá có cấu trúc:
- **`noul`**: Trả về xác suất từ `0` đến `1` cho một câu hỏi Đúng/Sai.
- **`choice`**: Chọn phương án phù hợp nhất trong danh sách định sẵn kèm phân phối xác suất.
- **`score`**: Chấm điểm theo bộ tiêu chí xếp bậc rõ ràng.

Chúng phản hồi nhanh (`~40–200ms`) và **không sinh chữ giải thích (`0` output token)**. Tuy nhiên, trên thực tế rất ít người ghép được Clef và Jev vào công việc hàng ngày vì hai rào cản:

1. **Chưa có tầng kết nối trực tiếp với AI Agent**: Tài liệu của hãng chủ yếu hướng dẫn lập trình viên nhúng SDK vào backend sản phẩm riêng, chưa có công cụ đứng cạnh hỗ trợ chính quá trình làm việc với Agent.
2. **Dễ gọi sai nguyên tắc thiết kế câu hỏi của dòng mô hình quyết định**:
   - Gộp nhiều điều kiện `"hoặc"` / `"và"` trong cùng một câu hỏi khiến xác suất bị chia nhỏ, thiếu chính xác.
   - Gửi hàng chục đoạn dữ liệu trong 1 request nhưng quên rằng **mô hình không đọc tên khóa (ID) của câu hỏi**, dẫn đến trả lời nhầm đoạn nếu nội dung câu hỏi không chỉ rõ đường dẫn dữ liệu.
   - Gửi chuỗi chữ lộn xộn thay vì cấu trúc JSON rõ nghĩa, hoặc dùng nhầm chỉ số `confidence` làm ngưỡng quyết định thay vì đặt ngưỡng trực tiếp trên xác suất `noul`.

### Cách Tokgon Vận Hành Clef &amp; Jev

- **Chuẩn hóa dữ liệu &amp; câu hỏi tự động**: Tự ẩn thông tin nhạy cảm (`.env`, `Bearer`, `sk-*`, `apikey_*`), đóng gói dữ liệu thành JSON có cấu trúc (`StateObj < 12 KB`), tách riêng từng câu hỏi `noul` đơn lẻ và gắn rõ đường dẫn từng phần dữ liệu trong câu hỏi.
- **Kết hợp quy tắc trong code trước khi gọi API**: Các bước kiểm tra xác định (như xóa mã màu ANSI, gom dòng log trùng lặp, đếm số file vừa sửa) được xử lý ngay bằng Go trong `< 2ms`. Clef và Jev chỉ đảm nhận phần đánh giá ngữ nghĩa mà thuật toán thường không phân biệt được.
- **Cụm xoay tua khóa API 4 lớp**: Tra bộ đệm SQLite trước (`0ms`) → xoay tua qua các tài khoản **Cloudflare Clef miễn phí (`N × 9.000 Neurons/ngày = $0`)** → tự động chuyển sang **TypeSafe Jev** khi các tài khoản miễn phí chạm hạn mức ngày → dự phòng cục bộ khi mất mạng.

<p align="center">
  <img src="docs/assets/workflow-animated.vi.svg" alt="Sơ đồ hoạt động của Tokgon khi kết hợp Cloudflare Clef và TypeSafe Jev" width="980" />
</p>

### Quy trình phối hợp 4 làn từ lúc gửi yêu cầu đến cuối lượt

<p align="center">
  <img src="docs/assets/workflow-lanes.vi.svg" alt="Quy trình phối hợp 4 làn của Tokgon" width="980" />
</p>

> Xem thêm bản đồ tương tác trực tiếp trên trình duyệt (hỗ trợ phím `/` tìm kiếm, `F` toàn màn hình, `M` chạy lại hiệu ứng):
> - [Sơ đồ quy trình làm việc tương tác (`workflow.html`)](https://truongqv12.github.io/tokgon/workflow.html)
> - [Sơ đồ kiến trúc hệ thống tương tác (`architecture.html`)](https://truongqv12.github.io/tokgon/architecture.html)

---

## Giao Diện Định Tuyến Clef / Jev &amp; Xuất Ảnh Tổng Hợp (`tokgon dashboard`)

Lệnh `tokgon dashboard` mở trung tâm quản lý định tuyến theo phong cách Gateway trực quan (`0 MB` tiến trình chạy ngầm khi đóng), hiển thị rõ:
- **Thống kê phân luồng 4 lớp**: Đếm chính xác từng lượt đi qua **`SQLite Cache` (`0ms`)**, **`Cloudflare Clef` (`$0` miễn phí)**, **`TypeSafe Jev` (`jev-latest`)** và **`Local Go` (`< 2ms`)**, tách bạch theo từng tác vụ (`filter_log`, `rank_context`, `stop_gate`, `audit`, `decide`).
- **Quản lý cụm tài khoản &amp; hạn mức**: Theo dõi trạng thái từng khóa (`READY` / `COOLDOWN 429`), hạn mức `9.000 Neurons/ngày`, đồng hồ đếm ngược reset `00:00 UTC`, độ trễ thực tế (`RTT ms`), nút bấm kiểm tra kết nối trực tiếp và thêm khóa ngay trên giao diện.
- **Nhật ký từng lượt gọi &amp; Xuất ảnh `1600×900` PNG**: Xem chi tiết từng request đi qua Clef/Jev kèm xác suất trả về, tự động ẩn tên thư mục dự án riêng tư khi xuất thẻ ảnh thống kê:

<p align="center">
  <img src="docs/assets/dashboard-router-view.png" alt="Giao diện định tuyến Clef và Jev, quản lý hạn mức và nhật ký trực tiếp trên Tokgon Dashboard" width="980" />
</p>

<p align="center">
  <img src="docs/assets/dashboard-flex-card.png" alt="Ảnh tổng hợp định tuyến Clef/Jev và quy mô token đa Agent xuất từ Tokgon Dashboard" width="960" />
</p>

---

## Cài Đặt &amp; Tự Động Cập Nhật

### 1. Cài đặt Binary + Tự động đăng ký MCP, Quy tắc ngắn (~80 tok) &amp; Kiểm tra cuối lượt

**Linux, CentOS Server &amp; macOS:**
```sh
curl -fsSL https://raw.githubusercontent.com/truongqv12/tokgon/main/install.sh | sh
```

**Windows (PowerShell):**
```powershell
irm https://raw.githubusercontent.com/truongqv12/tokgon/main/install.ps1 | iex
```

### 2. Cài đặt Skill đi kèm (tùy chọn cho Cursor, OpenCode, Windsurf hoặc Claude Marketplace)

```bash
npx skills add truongqv12/tokgon --skill tokgon

# Hoặc qua Claude Code Plugin Marketplace
claude plugin marketplace add truongqv12/tokgon
claude plugin install tokgon@tokgon-marketplace
```

---

## Hướng Dẫn Lấy Khóa Cloudflare Clef &amp; TypeSafe Jev

Ngay khi mới cài, Tokgon vẫn chạy bình thường bằng bộ xử lý cục bộ (`$0`). Khi thêm khóa Clef hoặc Jev, hệ thống sẽ bật đầy đủ tính năng chấm điểm xác suất đa ngôn ngữ:

1. **Lấy khóa Cloudflare Clef miễn phí (`10.000 Neurons/ngày = $0`, không cần thẻ tín dụng)**:
   - Đăng nhập [dash.cloudflare.com](https://dash.cloudflare.com/) → menu trái chọn **AI** → **Workers AI** → sao chép **Account ID** (32 ký tự).
   - Bấm **Use REST API** → **Create a Workers AI API Token** (quyền `Workers AI: Read & Edit`) → sao chép **API Token**.
2. **Lấy khóa TypeSafe Jev (dùng chính hoặc làm khóa dự phòng `backup`)**:
   - Đăng nhập [console.typesafe.ai/home](https://console.typesafe.ai/home) → mục **API Keys** → **Create API Key** (`apikey_...`).

```bash
tokgon auth wizard
tokgon auth add-cf --name cf-free-1 --account "<ACCOUNT_ID_1>" --token "<API_TOKEN_1>" --tier free
tokgon auth add-cf --name cf-free-2 --account "<ACCOUNT_ID_2>" --token "<API_TOKEN_2>" --tier free
tokgon auth add-jev --name jev-backup --key "<JEV_API_KEY>" --tier backup
tokgon doctor
```

---

## Số Liệu Đối Chứng Thực Tế (`1.195` Phiên Làm Việc)

Kết quả đo trực tiếp bằng `tokgon bench` và `tokgon audit` trên 1.195 phiên (`668` Claude Code, `518` Antigravity, `9` Codex CLI) khi kết nối với `jev-latest`:

| Hạng mục đo | Kết quả ghi nhận | Ghi chú |
| :--- | :--- | :--- |
| **Đối chiếu quyết định (`tokgon bench replay`)** | Đồng thuận **`100,0%`** với `jev-latest` (`P50 = 207ms`) | Chạy ngoại tuyến trên lịch sử `.jsonl`, tốn `0` quota của Agent |
| **Lọc log build/test lớn (`tokgon bench savings`)** | Giảm ròng **`-62,7%` đến `-91,2%`** token (đã trừ `220` tok gọi MCP) | Giữ đủ **`100,0%`** các dòng báo lỗi Panic / FAIL / Error |
| **Tỷ lệ tận dụng bộ nhớ đệm (`Prompt Cache`)** | Đạt **`92,4%`** | Giữ nguyên model chính xuyên suốt phiên làm việc |
| **Kiểm toán lãng phí 30 ngày (`tokgon audit`)** | Chỉ ra **`82,69M` token thừa có thể cắt giảm** | Gồm `68,49M` token từ log dài và `14,19M` token đọc lặp file |

---

## Định Hướng Phát Triển Cho Nhiều Mảng Công Việc

Ngoài hỗ trợ lập trình, cơ chế dùng Clef và Jev để sàng lọc và chấm điểm có cấu trúc trước khi đưa vào mô hình chính đang được mở rộng cho:

- **v1.0 (Hiện tại)** — Lọc log dài, xếp hạng file liên quan, chấm xác suất `noul`/`choice`/`score` qua MCP, xoay tua khóa Clef/Jev 4 lớp và kiểm toán lịch sử làm việc.
- **v1.2 — Đọc &amp; đối chiếu bộ tài liệu dài**: Chấm mức độ liên quan từng mục trong báo cáo, hợp đồng, tài liệu PDF/Markdown lớn để chỉ trích phần cần thiết đưa vào mô hình tổng hợp.
- **v1.4 — Phân loại dữ liệu &amp; vận hành**: Lọc bảng dữ liệu lớn (CSV/JSON) và phân nhóm yêu cầu/hội thoại hàng loạt qua cụm Clef miễn phí trước khi chuyển cho Agent xử lý.
- **v2.0 — Kiểm tra chất lượng nội dung &amp; quản lý hạn mức nhóm Agent**: Tự động đối chiếu trích dẫn, chấm điểm tiêu chí biên tập và theo dõi chi phí theo thời gian thực.

---

## Các Lệnh Thường Dùng &amp; Biên Dịch Từ Mã Nguồn

```bash
tokgon setup                        # Tự nhận diện Agent, sao lưu cấu hình, đăng ký MCP & Hook
tokgon doctor                       # Kiểm tra cài đặt & đo độ trễ thực tế tới từng khóa Clef / Jev
tokgon stats [--days 30]            # Xem bảng thống kê token, Cache %, đọc lặp & sửa lặp
tokgon audit [--days 30]            # Chấm điểm cách làm việc (0-100) & tìm điểm gây tốn token
tokgon bench [all|savings|replay]   # Đo đối chứng trước/sau trên dữ liệu thật của máy
tokgon dashboard [--port 19460]     # Mở giao diện thống kê Web & xuất ảnh tổng hợp PNG
tokgon update                       # Cập nhật bản mới từ GitHub Releases (có kiểm tra SHA-256)
```

```bash
# Biên dịch từ mã nguồn (Go 1.24+, mã nguồn tiếng Anh, không dùng CGO)
CGO_ENABLED=0 go test -v ./...
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tokgon ./cmd/tokgon
```

Phát hành theo giấy phép mã nguồn mở [MIT License](LICENSE).
