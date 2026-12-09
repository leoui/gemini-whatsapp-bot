# Instalasi botkita di Oracle Cloud Always Free

Waktu: sekitar 30–45 menit. Biaya: Rp 0, asal tetap memakai resource berlabel **Always Free**.

Pembagian kerja:
- **Mac kamu:** build binary dan kirim ke server.
- **Oracle:** server tempat bot berjalan 24 jam.
- **Cloudflare:** dashboard `botkita.pages.dev` dan tunnel `botkita-api.leoui.me` (keduanya sudah disiapkan).

---

## 1. Daftar Oracle Cloud

1. Buka https://signup.cloud.oracle.com dan daftar.
2. **Home Region**: pilih **Singapore** (paling dekat). Region ini tidak bisa diganti setelah akun jadi.
3. Oracle meminta kartu kredit/debit untuk verifikasi identitas. Biasanya ada tahanan sementara sekitar $1 yang dikembalikan. Kamu tidak akan ditagih selama tetap di Always Free.
4. **Jangan** klik "Upgrade to Pay As You Go". Dengan begitu akunmu tidak bisa ditagih sama sekali.

## 2. Buat kunci SSH (di Mac)

```bash
ssh-keygen -t ed25519 -f ~/.ssh/botkita -C botkita
```

Isi passphrase kalau mau, supaya kunci lebih aman. Isi kunci publiknya:

```bash
cat ~/.ssh/botkita.pub
```

## 3. Buat server (Compute Instance)

Di Oracle Console, buka **Menu → Compute → Instances → Create instance**.

| Bagian | Isi |
|---|---|
| Name | `botkita` |
| Image | **Canonical Ubuntu 24.04** (jangan pilih yang "Minimal") |
| Shape | **Ampere → VM.Standard.A1.Flex**, 1 OCPU, 6 GB RAM (label *Always Free-eligible*) |
| Networking | Create new VCN, public subnet, **Assign a public IPv4 address: Yes** |
| Add SSH keys | **Paste public keys**, lalu tempel isi `~/.ssh/botkita.pub` |
| Boot volume | biarkan default (≈47 GB, masih gratis) |

Klik **Create**. Setelah statusnya **Running**, salin **Public IP address**.

> Kalau muncul "Out of capacity" untuk Ampere, coba lagi beberapa jam kemudian atau pilih Availability Domain lain.
> Alternatifnya, pilih **VM.Standard.E2.1.Micro** (AMD, 1 GB RAM, juga gratis). Bot ini cukup memakai sekitar 100 MB RAM.
> Kalau memakai AMD, ganti `make dist` di langkah 5 dengan `make linux-amd64 && cp deploy/install.sh deploy/wabot.service dist/`.

## 4. Kunci firewall Oracle (hanya SSH dari IP VPN)

Bot **tidak butuh port masuk apa pun**, karena dashboard tersambung ke bot lewat Cloudflare Tunnel.

1. Buka **Instance → Primary VNIC → Subnet → Security Lists → Default Security List**.
2. Di **Ingress Rules**, edit aturan port **22**. Ganti Source CIDR `0.0.0.0/0` menjadi **`108.61.75.9/32`** (IP VPN kamu).
3. Hapus aturan ingress lain kalau ada, kecuali aturan ICMP bawaan.

Akibatnya, SSH ke server hanya bisa dilakukan saat VPN aktif.

## 5. Build dan kirim bot (di Mac, VPN aktif)

```bash
cd ~/Documents/Claude/Wabot/wabot-go
make dist
```

Ganti `IP_SERVER` dengan Public IP dari langkah 3:

```bash
scp -i ~/.ssh/botkita -r dist ubuntu@IP_SERVER:~/botkita
```

```bash
ssh -i ~/.ssh/botkita ubuntu@IP_SERVER
```

## 6. Jalankan installer (di server)

```bash
cd ~/botkita && sudo ./install.sh
```

Installer akan meminta isian berikut. Ketikan untuk semua kunci tidak ditampilkan di layar.

| Pertanyaan | Isi |
|---|---|
| GEMINI_API_KEY | Semua key Gemini, dipisah koma: `AIza...,AIza...,AIza...` |
| GROQ / CLAUDE / POLLINATIONS | Isi kalau punya; tekan Enter untuk lewati |
| GOOGLE_CLIENT_ID / SECRET / REFRESH_TOKEN | Lewati dulu (Enter); untuk Calendar dan Drive, lihat langkah 9 |
| OWNER_NUMBERS | Nomor WhatsApp **kamu** (pengelola), format `628xxxxxxxxxx` |
| ADMIN_ALLOWED_IPS | Tekan Enter (default `108.61.75.9`) |
| Cloudflare tunnel token | Lihat di bawah |

**Token tunnel** ada di Mac kamu, di file `~/Documents/Claude/Wabot/secrets/tunnel-token`. Untuk menyalinnya, jalankan perintah ini **di terminal Mac**, lalu tempel (Cmd+V) saat diminta:

```bash
pbcopy < ~/Documents/Claude/Wabot/secrets/tunnel-token
```

Di akhir proses, installer menampilkan dua nilai **satu kali saja**:
- `ADMIN TOKEN`: dipakai untuk login dashboard.
- `MEMORY/BACKUP KEY`: dipakai untuk membuka memori dan backup.

**Simpan keduanya di password manager.**

## 7. Hubungkan dashboard dan pindai QR

1. Pastikan VPN aktif, lalu buka https://botkita.pages.dev dan login dengan kode email.
2. Di form **Hubungkan ke bot**:
   - **URL Admin API:** `https://botkita-api.leoui.me` (sudah terisi otomatis)
   - **Token admin:** `ADMIN TOKEN` dari langkah 6
3. Di kartu **Perangkat WhatsApp** muncul QR. Di HP yang memakai nomor bot, buka **WhatsApp → Perangkat tertaut → Tautkan perangkat**, lalu pindai QR itu.
4. Di dashboard, buka **Pengaturan** dan isi **nomor yang diizinkan chat**.

> Gunakan **nomor khusus untuk bot**, bukan nomor pribadimu. Biarkan pengaturan "Perilaku manusia" tetap aktif.

## 8. Pakai di grup

1. Tambahkan nomor bot ke grup WhatsApp.
2. Kamu (owner) kirim di grup: `@namabot /bot on`.
3. Member memanggil bot dengan `@namabot pertanyaan...`.

## 9. (Opsional) Google Calendar dan backup Drive

Fitur ini butuh OAuth client Google yang baru. Buat di https://console.cloud.google.com:
1. Buka **APIs & Services → Credentials → Create OAuth client ID** dengan tipe **Desktop app**.
2. Aktifkan **Google Calendar API** dan **Google Drive API**.

Setelah itu, minta saya membuatkan refresh token-nya. Lalu jalankan `sudo ./install.sh` lagi: rahasia yang sudah ada tetap dipakai, hanya yang kosong yang ditanyakan.

## Perawatan

| Keperluan | Perintah |
|---|---|
| Lihat log | `sudo journalctl -u wabot -f` |
| Status | `systemctl status wabot cloudflared` |
| Update bot | Di Mac, ulangi `make dist` dan `scp`, lalu di server: `cd ~/botkita && sudo ./install.sh --update` |
| Restart | `sudo systemctl restart wabot` |

**Catatan Oracle:** akun Always Free bisa mengambil kembali instance yang menganggur lama (CPU di bawah sekitar 20% selama 7 hari). Bot ini memang ringan. Kalau suatu saat instance dihentikan, cukup **Start** lagi dari console. Data bot tetap aman di disk.
