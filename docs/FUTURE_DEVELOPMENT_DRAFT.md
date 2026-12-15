# Draft Pengembangan Berikutnya (Backlog Teknis Tether)

> **Status**: **DRAFT (Belum Diimplementasikan — Disimpan sebagai Referensi Pengembangan)**
> **Prioritas Aktif Saat Ini**: [PAGINATION_SYSTEM_DESIGN.md](PAGINATION_SYSTEM_DESIGN.md)
> **Draft Terkait**: [LAZY_PART_SCOPED_LSP_DRAFT.md](LAZY_PART_SCOPED_LSP_DRAFT.md)

Dokumen ini mencatat ide pengembangan dan temuan teknis yang sengaja ditunda agar tidak melebar dari scope implementasi aktif.

---

## 1. Non-Blocking Update Check & Version Drift Detection

### Latar Belakang
- Saat ini Tether belum memiliki pengecekan rilis baru (hanya konstanta `core.AppVersion` di `internal/core/engine.go`).
- Karena Tether bersifat *local-first* dan *offline-safe*, pengecekan update tidak boleh memblokir startup atau membocorkan data proyek.

### Desain yang Disarankan
- **Isolasi state**: simpan cache hasil cek di file terpisah (`~/.config/tether/update-check.json`, atomic write via `WriteSecureJSON`, TTL 24 jam) — **jangan** menyentuh `.tether/session.db`, `credentials.json`, atau `config.json`.
- **Eksekusi non-blocking**: goroutine background dengan timeout ketat (2–3 detik), bisa dimatikan via setting / env (`TETHER_NO_UPDATE_CHECK=1` atau flag `--no-update-check`).
- **Jalur yang WAJIB dilewati (0 ms overhead)**: `tether hook` (budget latensi milidetik) dan `tether mcp` (stdio JSON-RPC sensitif stdout). Hanya aktif di `tether web`, TUI, `tether status`, `tether doctor`, dan `tether version --check`.
- **Web UI Frontend ↔ Backend Version Drift**: bandingkan `version` dari `/api/v1/health` (atau SSE) terhadap versi bundle UI yang sedang berjalan; jika server baru saja direstart ke versi lebih baru, tampilkan banner tawaran reload.
- **Catatan jika nanti menambah self-update (`tether update`)**:
  - Verifikasi checksum SHA-256 rilis GitHub sebelum mengganti binary.
  - Linux/macOS: atomic temp + `os.Rename` (proses aktif tetap aman di RAM hingga restart).
  - Windows: rename binary aktif ke `tether.exe.old`, tempatkan binary baru, dan bersihkan `.old` pada startup berikutnya.
  - Jangan memaksa restart `tether web` saat masih ada active turn, pending approval, Crew lease, atau PTY aktif.

---

## 2. Live Git Branch Switching Awareness

### Temuan Risiko di Kode Saat Ini
Audit terhadap seluruh pemakaian `Engine.Branch` menemukan bahwa mengubah `e.Branch` secara langsung saat runtime **berisiko bug** jika dilakukan sembarangan:
1. **Data Race**: `e.Branch` adalah field `string` biasa tanpa mutex yang dibaca paralel dari banyak goroutine (`internal/webui/api.go`, `auth.go`, `workspace_manager.go`, `internal/harness/cache.go`, `internal/core/threads.go`). Mutasi live tanpa enkapsulasi mutex akan gagal di `go test -race`.
2. **Bentrok KV-Cache Prefix**: `internal/harness/cache.go` menyisipkan `r.engine.Branch` ke dalam prompt prefix yang dibekukan untuk menjaga KV-cache hit.
3. **Session & Todo Branch Scoping**: `sessions` dan `adoptPreviousTODOs` terikat pada branch saat `NewEngine()` dimulai, sehingga sekadar mengubah string branch tidak otomatis memindahkan konteks sesi/todo.

### Opsi Implementasi Aman (Bertahap)
- **Tahap 1 (Small, Zero-Risk — Display-Only)**: tampilkan live branch dari `core.DetectGitBranch(eng.Workspace)` (<0.1 ms) di endpoint `/api/v1/project` (misal sebagai `live_branch`) tanpa memutasi `e.Branch`. Jika `live_branch != e.Branch`, Web UI cukup menampilkan badge/notifikasi halus *"Branch changed to X — start a new thread or reload workspace"*.
- **Tahap 2 (Medium — Full Branch-Aware Runtime)**:
  - Ubah akses `e.Branch` menjadi method `e.GetBranch()` yang dilindungi `e.mu.RLock()`.
  - Tambahkan aksi eksplisit `"Switch Workspace to Current Branch"` di UI yang aman menutup/membuat sesi baru untuk branch aktif dan menyegarkan RepoMap + `FilesTab` + `DiffsTab` tanpa merusak turn yang sedang berjalan.

---

## 3. Lazy, Part-Scoped, Read-Only Native LSP

Detail lengkap tersedia di [LAZY_PART_SCOPED_LSP_DRAFT.md](LAZY_PART_SCOPED_LSP_DRAFT.md) — inti desainnya adalah lazy-spawn berbasis *part/module* (`go.work`/`go.mod`, `tsconfig.json`, `pyproject.toml`), idle-eviction otomatis, filter `.tether/ignore`, dan fallback mulus ke `repomap` / Serena MCP.
