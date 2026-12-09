# Instalasi botkita di Google Cloud (e2-micro Free Tier)

Waktu: sekitar 30 menit. Biaya: Rp 0, **asal** setelan di bawah diikuti persis. Free Tier hanya berlaku untuk e2-micro di region AS tertentu dengan disk standard.

Server ini memakai skrip `install.sh` dan Cloudflare Tunnel (`botkita-api.leoui.me`) yang sama dengan panduan Oracle.

---

## 1. Daftar Google Cloud

1. Buka https://console.cloud.google.com/freetrial dan login dengan akun Google-mu.
2. Isi negara **Indonesia** dan data kartu kredit/debit. Kartu ini hanya untuk verifikasi.
3. Kamu mendapat kredit trial $300 untuk 90 hari. **Free Tier e2-micro tetap gratis setelah trial habis**, selama akun tidak di-upgrade ke paid dan setelan di bawah diikuti.

> Matikan VPN saat mendaftar, sama seperti di Oracle.

## 2. Pasang pagar biaya (wajib, 2 menit)

1. Buka **Billing → Budgets & alerts → Create budget**.
2. Amount: **$1**. Alert di 50%, 90%, dan 100%. Notifikasi dikirim ke emailmu.

Kalau ada setelan yang terlewat, kamu langsung tahu sebelum biayanya membesar.

## 3. Buat kunci SSH (di Mac)

```bash
ssh-keygen -t ed25519 -f ~/.ssh/botkita -C botkita
```

```bash
cat ~/.ssh/botkita.pub
```

## 4. Buat VM

Buka **Compute Engine → VM instances → Create instance**. Kalau diminta, aktifkan Compute Engine API dulu.

| Bagian | Isi (harus persis) |
|---|---|
| Name | `botkita` |
| Region | **us-west1 (Oregon)**, **us-central1 (Iowa)**, atau **us-east1 (South Carolina)**; hanya ketiga region ini yang gratis |
| Machine type | **E2 → e2-micro** (2 vCPU shared, 1 GB) |
| Boot disk | **Change** → Ubuntu → **Ubuntu 24.04 LTS (x86/64)**, disk type **Standard persistent disk**, size **30 GB** |
| Firewall | **Jangan** centang Allow HTTP/HTTPS |
| Advanced → Security → Manage access → Add item | Tempel isi `~/.ssh/botkita.pub` |

Halaman pembuatan VM menampilkan perkiraan biaya bulanan. Perkiraan itu belum memotong Free Tier, jadi abaikan angkanya; yang menentukan adalah tagihan dan budget alert.

Klik **Create**, lalu salin **External IP**.

## 5. Kunci firewall (hanya SSH dari IP VPN)

Buka **VPC network → Firewall**:
1. Edit **default-allow-ssh** → Source IPv4 ranges: ganti `0.0.0.0/0` menjadi **`108.61.75.9/32`**.
2. **Hapus** (atau disable) **default-allow-rdp**.

Bot tidak butuh port masuk apa pun, karena dashboard tersambung lewat Cloudflare Tunnel.

## 6. Build dan kirim bot (di Mac, VPN aktif)

e2-micro memakai prosesor AMD64, jadi build-nya berbeda dari Oracle Ampere:

```bash
cd ~/Documents/Claude/Wabot/wabot-go
make dist-amd64
```

Ganti `IP_SERVER` dengan External IP dari langkah 4. Username di Google Cloud = nama di akhir kunci SSH, yaitu `botkita`:

```bash
scp -i ~/.ssh/botkita -r dist botkita@IP_SERVER:~/botkita
```

```bash
ssh -i ~/.ssh/botkita botkita@IP_SERVER
```

## 7. Tambah swap (RAM e2-micro hanya 1 GB)

Di server:

```bash
sudo fallocate -l 1G /swapfile && sudo chmod 600 /swapfile && sudo mkswap /swapfile && sudo swapon /swapfile && echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
```

## 8. Jalankan installer

```bash
cd ~/botkita && sudo ./install.sh
```

Isiannya sama dengan langkah 6 di [ORACLE_FREE.md](ORACLE_FREE.md):
- Key Gemini, dipisah koma.
- Nomor WhatsApp-mu sebagai owner.
- `ADMIN_ALLOWED_IPS`: Enter.
- Token tunnel. Salin dulu di Mac dengan perintah di bawah, lalu tempel saat diminta.

```bash
pbcopy < ~/Documents/Claude/Wabot/secrets/tunnel-token
```

Simpan **ADMIN TOKEN** dan **MEMORY/BACKUP KEY** yang ditampilkan di akhir instalasi.

## 9. Hubungkan dashboard dan pindai QR

1. Dengan VPN aktif, buka https://botkita.pages.dev dan login dengan kode email.
2. URL Admin API sudah terisi `https://botkita-api.leoui.me`. Tempel **ADMIN TOKEN**, lalu klik Hubungkan.
3. Pindai QR dari WhatsApp nomor bot: **Perangkat tertaut → Tautkan perangkat**.
4. Isi nomor yang diizinkan di **Pengaturan**.

## Batas Free Tier yang perlu diketahui

- **Trafik keluar: 1 GB/bulan gratis.** Chat teks sangat kecil. Yang besar adalah gambar dan file yang dikirim bot. Kelebihan trafik dikenai sekitar $0,12/GB, dan budget alert $1 akan memberi tahu kamu.
- **IP publik:** Google menagih IPv4 eksternal untuk sebagian VM. Pantau **Billing → Reports** di minggu pertama. Kalau ada tagihan IP, beri tahu saya; bot bisa dijalankan tanpa IP publik dengan cara lain.
- Hanya **1 VM e2-micro** yang gratis per akun. Jangan membuat VM kedua.

## Perawatan

| Keperluan | Perintah |
|---|---|
| Log | `sudo journalctl -u wabot -f` |
| Status | `systemctl status wabot cloudflared` |
| Update | Di Mac: `make dist-amd64` dan `scp` → di server: `cd ~/botkita && sudo ./install.sh --update` |
