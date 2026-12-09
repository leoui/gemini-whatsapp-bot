# wabot — Security Review & Go Rewrite

Sumber: `leoui/gemini-whatsapp-bot` @ `234823e` (Node.js/Electron, ±7.700 baris). Hasil: `wabot-go` (Go 1.27.4) + web admin di Cloudflare Pages: https://botkita.pages.dev

## 1. Temuan pada kode asli

| # | Severity | Temuan | Lokasi | Perbaikan di Go |
|---|---|---|---|---|
| 1 | **Critical** | Command injection + root RCE dari Manager: `vps:setEnv` menulis `Environment=K=V` tanpa menolak newline. Nilai `x\nExecStartPre=...` menyisipkan directive systemd yang jalan sebagai root. `botDir` dan `serviceName` juga diinterpolasi ke perintah shell. | `manager/main.js:306-420` | Manager SSH dihapus. Diganti Admin API bertipe, tanpa shell. Config dan secret hanya lewat env. |
| 2 | **Critical** | SSH sebagai `root` dengan password tersimpan plaintext (`~/.bot-manager-settings.json`), tanpa verifikasi host key (bisa MITM). | `manager/main.js:241-283` | Tidak ada SSH. Akses lewat Cloudflare Tunnel + Access + bearer token. |
| 3 | **Critical** | Path traversal: nama file dokumen dari pengirim WA dipakai langsung di `path.join`, jadi `../../.ssh/authorized_keys` bisa ditulis. Nama file dari LLM juga begitu (prompt injection). | `fileManager.js:76-84`, `gemini.js:509` | `os.Root` (tidak bisa keluar dari folder, juga lewat symlink), allowlist ekstensi, nama acak, `O_EXCL`, mode 0600. Diuji + fuzz. |
| 4 | **High** | Spam/impersonation relay: siapa pun yang diizinkan bisa menyuruh bot mengirim `[SEND_TO:any:…]` ke nomor mana saja. Bisa juga dipicu lewat prompt injection di dokumen atau gambar. | `server.js:509-700`, `gemini.js:92` | Hanya OWNER. Target wajib ada di allowlist. Teks disanitasi. Setiap kiriman dicatat di audit log. |
| 5 | **High** | Default terbuka: `allowedContacts` kosong berarti semua orang bisa memakai bot (dan menghabiskan kuota API berbayar). | `server.js:122-125` | Deny-all. Bot menolak start kalau allowlist kosong. |
| 6 | **High** | Status API di `0.0.0.0:3001` tanpa auth. `/logs` membocorkan 50 pesan terakhir pengguna (PII). | `server.js:889-915` | Bind ke loopback, bearer token (constant-time), lockout brute-force, CORS ke origin Pages saja, `/logs` dihapus. |
| 7 | **High** | Session cookie Yahoo asli ikut di-commit ke repo publik. | `yf_cookie.txt` | Tidak memakai cookie. **Hapus file itu dari riwayat git dan anggap sudah bocor.** |
| 8 | Medium | Bypass whitelist health check: dicek dengan `includes()`, jadi nomor `99628111222333` lolos untuk `628111222333`. | `healthCheck.js:59` | Normalisasi ke digit, lalu dicocokkan persis. Diuji. |
| 9 | Medium | Secret disimpan plaintext di `~/.gemini-whatsapp-bot-config.json`, ikut fitur export/import, dan ditampilkan lewat health report. | `config.js` | Env atau `*_FILE` (wajib 0600) / systemd-creds. Tipe `Secret` selalu menulis `[REDACTED]`. Tidak ada export. |
| 10 | Medium | Regex injection: `GROUP_TRIGGER` dimasukkan ke `new RegExp`. | `server.js:110` | Dicocokkan sebagai teks literal. |
| 11 | Medium | `shell.openExternal(url)` tanpa validasi skema URL. | `main.js:1022`, `manager/main.js:77` | Desktop app dihapus. Web app memaksa HTTPS dan diberi CSP ketat. |
| 12 | Medium | Tidak ada rate limit, batas ukuran media, atau batas jumlah reminder per user. Bisa jadi DoS dan menghabiskan biaya. | seluruh pipeline | Token bucket per pengirim, `MAX_MEDIA_MB` dicek sebelum download, kuota task, worker pool dibatasi 8. |
| 13 | Low | Riwayat chat disimpan plaintext di disk. Error upstream (yang bisa memuat data request) diteruskan ke user. | `gemini.js:156-175` | Riwayat hanya di memori (20 giliran). User hanya menerima pesan error generik. |
| 14 | Low | Ticker dari user diinterpolasi langsung ke URL Yahoo. | `investorService.js` | Regex ketat + `url.PathEscape`. |

## 2. Hardening tambahan (praktik enterprise)
- **Fail closed:** konfigurasi divalidasi saat start. Proses menolak jalan sebagai root, menolak data dir yang bukan 0700, dan menolak status API publik.
- **Prompt-injection guard:** input user dibungkus `<user_input>`, system prompt memberi aturan prioritas, dan `/gm`/`/cl` tidak bisa memicu aksi apa pun.
- **HTTP client:** timeout, body maksimal 8 MiB, tidak mengikuti redirect (supaya kredensial tidak terbawa), API key di header dan tidak pernah di URL.
- **Supply chain:** dependency turun dari ~12 paket npm (+ ratusan transitif) menjadi whatsmeow + SQLite murni Go. Tanpa SDK vendor.
- **Runtime:** unit systemd dengan sandbox penuh (`ProtectSystem=strict`, `SystemCallFilter`, `MemoryDenyWriteExecute`, tanpa capability). Dockerfile distroless nonroot read-only.
- **Logging:** JSON terstruktur (slog), nomor telepon di-mask, tanpa isi pesan.

## 3. Verifikasi
- `go vet` lolos, `go test -race` lolos (9 tes keamanan + fuzz `SafeName`).
- `govulncheck`: **No vulnerabilities found** (setelah toolchain dinaikkan ke go1.27.4 untuk GO-2026-6859).
- `gosec`: 0 temuan (temuan path dari env operator ditandai `#nosec` beserta alasannya).
- Binary jalan dan menolak start ketika konfigurasinya tidak aman (sudah dicoba).
- Web app sudah live, header CSP/HSTS/XFO terverifikasi.

## 4. Belum di-port (sengaja atau perlu keputusan)
- Google Calendar, backup ke Google Drive, pembuatan gambar Pollinations, generator XLSX/PPTX/PDF, human-behavior delay. Fitur-fitur ini menambah surface OAuth/file. Bisa ditambahkan kemudian di atas `files.Store`.
- Belum diuji end-to-end dengan akun WhatsApp asli (butuh pairing QR di server).
- Mengubah config dari web sengaja dibuat read-only. Allowlist dan key diubah lewat env + restart.

## 5. Deploy singkat
1. `make build`, salin `bin/wabot` ke `/usr/local/bin`, buat user `wabot`, pasang `deploy/wabot.service`.
2. `openssl rand -hex 32` untuk token, lalu simpan via `systemd-creds encrypt`.
3. `cloudflared` dengan `deploy/cloudflared.yml` + aplikasi Cloudflare Access untuk host API.
4. Buka https://botkita.pages.dev, isi URL API dan token, lalu scan QR pairing.


## 6. Update — features ported, groups, access lock-down

| Feature | Go package | Controls |
|---|---|---|
| WhatsApp groups (@mention) | `internal/groups`, `internal/bot` | Group must be enabled by an owner (`/bot on` in group or `/join <link>` in DM). Bot answers only when @mentioned, replying to it, or with `GROUP_TRIGGER`. Non-allowlisted members get `RoleGroupMember`: chat, files and images only; no SEND_TO, calendar, `/cl`, `/health`. Blocked numbers stay blocked. Per-member and per-group rate limits. |
| XLSX / PDF / PPTX / CSV / text files | `internal/gen` | LLM never chooses paths (SafeName + os.Root); size caps on rows, cells, slides; formula-injection neutralized; format allowlist. |
| Image generation | `internal/imagegen` | Pollinations key in header (original leaked it in URL), Imagen fallback, magic-byte check, 10 MB cap. |
| Google Calendar | `internal/google` | Owner only; `calendar.events` scope; refresh token from `*_FILE` secret; no OAuth flow or token file inside the bot. |
| Google Drive backup | `internal/google`, `cmd/wabot` | `drive.file` scope; AES-256-GCM encrypted; reminders + group list only, never the WhatsApp session or keys. |
| humanBehavior (anti-ban pacing) | `internal/human` | Read receipt, length-based reading delay, 0.5–2 s thinking pause, "typing…" indicator sized by WPM (max 15 s), ±30 % jitter, global caps 5/min and 60/hour (messages wait, never burst), optional active hours. Applies to replies, files, images, SEND_TO and reminders. `HUMAN_*` env. |
| Gemini multi-key rotation | `internal/llm` | Comma-separated `GEMINI_API_KEY(_FILE)`. A key that returns 429/403 is parked for 2 min and the next key is used; the request fails only when all keys are parked. Usable-key count shown in the admin app. |

**Web app access**: `https://botkita.pages.dev` (and all preview URLs) is behind Cloudflare Access: owner e-mail login **and** source IP `108.61.75.9/32`. The admin API additionally enforces `ADMIN_ALLOWED_IPS` before checking the bearer token.

**Repository hygiene**: `yf_cookie.txt` (a live Yahoo session cookie) was purged from the entire git history. The cookie must still be considered compromised — sign out of all Yahoo sessions to revoke it.

## 7. Update — web settings and global memory

**Settings page** (`PUT /api/v1/settings`): allowed/blocked numbers, group switch and trigger, per-sender rate, and all human-pacing parameters. Changes apply live and are persisted to `settings.json` (0600). Server-side validation covers E.164 numbers, ranges, and unknown JSON fields (rejected, so a request cannot smuggle `owners` or keys). Each change writes an audit log line with the client IP. **Not editable from the web:** API keys and secrets, `OWNER_NUMBERS`, and network/CORS/IP settings. A leaked admin token therefore cannot steal keys or escalate to owner.

**Global memory** (`internal/memory`): per-chat history is owned by the bot, not by an API key or provider. Every Gemini key, Groq and Claude see the same history, so rotating to a fresh key continues the conversation. Turns are recorded only after a successful reply, so a failed attempt on an exhausted key neither loses nor duplicates context. History persists across restarts in `memory.bin`, encrypted with AES-256-GCM (`MEMORY_KEY`), with a turn limit, a TTL, and LRU eviction. `/reset` clears a chat's memory.
