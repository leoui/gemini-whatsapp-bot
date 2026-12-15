# botkita / wabot — hardened WhatsApp AI bot (Go)

Versi 4 adalah penulisan ulang total dalam Go dari bot Node.js sebelumnya, dengan hardening keamanan.
Detail temuan dan perbaikan ada di [SECURITY_REVIEW.md](SECURITY_REVIEW.md).

## Fitur
- Pola perilaku manusia anti-ban: tanda dibaca, delay membaca, indikator "mengetik…", jitter acak, batas 5 pesan/menit dan 60/jam, jam aktif opsional
- Chat AI: Gemini (beberapa key, rotasi otomatis saat kuota habis) dengan memori percakapan global terenkripsi yang tidak hilang saat ganti key atau restart (`/reset` untuk menghapus)
- Halaman Pengaturan di dashboard: nomor diizinkan/diblokir, grup, batas pesan, perilaku manusia; langsung berlaku, Groq untuk pesan ringan, Claude untuk `/cl` (khusus owner)
- Grup WhatsApp: undang bot ke grup, lalu owner mengirim `@bot /bot on` di grup itu, atau `/join <link undangan>` lewat DM. Member memanggil bot dengan @mention atau dengan membalas pesan bot.
- Membuat file XLSX, PDF, PPTX, CSV, TXT, MD, HTML, JSON
- Membuat gambar (Cloudflare Workers AI FLUX.2, dengan Google Imagen sebagai cadangan)
- Pengingat, Google Calendar (khusus owner), dan backup terenkripsi ke Google Drive
- Analisis saham `/gm` dan `/cl`
- Web admin di https://botkita.pages.dev, dilindungi Cloudflare Access (login email dan whitelist IP)

## Menjalankan
```bash
cp .env.example .env   # isi nilainya, rahasia lewat *_FILE
make build && ./bin/wabot
```
Untuk deployment production (systemd, Docker, Cloudflare Tunnel), lihat `deploy/` dan SECURITY_REVIEW.md bagian 5.

Versi Node.js lama (v3.x) masih bisa dilihat lewat tag git, dengan rahasia yang bocor sudah dihapus dari riwayat.
