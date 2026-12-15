# Draft Arsitektur: Lazy, Part-Scoped, Read-Only Native LSP

> **Status**: **DRAFT (Belum Diimplementasikan — Disimpan untuk Tahap Berikutnya)**
> **Konteks**: Alternatif ringan & zero-Python di dalam binary Go Tether untuk navigasi semantik ala Serena, sambil tetap mempertahankan Serena MCP sebagai *power-up* opsional untuk 80+ bahasa lainnya.

---

## 1. Masalah & Tujuan

- Agen coding berbasis `grep` + `read_file` boros token dan sering melewatkan *callers* lintas file atau implementasi interface.
- Membangun ulang seluruh ekosistem `solidlsp` (81 adapter language server di Serena) di Go tidak realistis untuk dipelihara.
- Sebaliknya, menyalakan semua Language Server sejak startup akan menghabiskan RAM (apalagi di mode Multi-Workspace `v0.4.0`) dan memperlambat startup.

**Tujuan**: Menyediakan kerangka **Lazy, Part-Scoped, Idle-Evicted, Read-Only LSP** di Go (`internal/lsp`) yang:
1. **0 MB RAM & 0 ms startup** saat tidak dipakai.
2. **On-demand & Part-Scoped**: LS baru di-spawn saat agen memanggil tool semantik pada file tertentu, dengan `rootUri` mengarah ke *part/module* yang tepat (bukan selalu root Git).
3. **Auto-idle-eviction**: LS otomatis dimatikan setelah menganggur (misal 5 menit) atau saat `WorkspaceSlot` ditutup.
4. **100% Patuh Guardrail Tether**: Semua input path dan output `Location`/`URI` wajib disaring lewat `mount.Engine` (`.tether/ignore`), dan v1 bersifat **strictly read-only** sehingga seluruh mutasi file tetap melewati tool Tether (approval gate + snapshot `/undo`).

---

## 2. Alur Kerja (Lazy + Part-Scoped)

```
Tool semantik dipanggil untuk file X (mis. find_references / definition / diagnostics)
  1. Validasi file X lewat mount.Engine (tolak jika ter-ignore / hidden)
  2. Deteksi bahasa dari ekstensi (.go, .ts/.tsx/.svelte, .py, .rs, .c/.cpp)
  3. Deteksi root "part":
       - Cek workspace marker lebih dulu bila ada (go.work, pnpm-workspace.yaml, Cargo.toml workspace)
       - Jika tidak ada, naik dari direktori file X ke marker terdekat (go.mod, tsconfig.json, pyproject.toml)
       - Batasi pencarian tidak keluar dari workspace root Tether
  4. Lookup pool client berdasarkan key (workspaceID, language, partRoot):
       - Hit (hangat)  → reset idle timer → kirim request LSP
       - Miss (dingin) → cek binary LS di $PATH (Bring-Your-Own-LS: gopls, typescript-language-server, pyright-langserver, rust-analyzer)
           • Binary ada       → lazy-spawn + tunggu readiness (bounded timeout ~8-10s)
           • Belum siap/gagal → fallback graceful ke pure-Go repomap / grep (dengan catatan status)
           • Binary tidak ada → fallback ke pure-Go repomap / saran Serena MCP
  5. Filter semua hasil Location/URI lewat mount.Engine sebelum dikembalikan ke LLM
```

---

## 3. Scope Kerangka v1 (Minimal & Minim Bug)

### Termasuk di v1
- **Paket `internal/lsp`**:
  - `Manager` (per-workspace / shared pool dengan `sync.Mutex`, idle sweeper, graceful `Close()`, process-group cleanup).
  - `PartResolver` (deteksi bahasa + root *part* monorepo).
  - `Client` JSON-RPC 2.0 `Content-Length` stdio minimal, termasuk handler *server-to-client requests* dasar (`workspace/configuration`, `client/registerCapability`, `window/workDoneProgress/create`) agar LS tidak hang.
  - Konversi posisi **UTF-16 ↔ UTF-8** yang teruji dengan unit test (emoji, CJK, panah Unicode).
  - Hook sinkronisasi file ringan: saat Tether selesai `write_file` / `edit_file` / `tether undo`, kirim `didChange`/`didSave` hanya ke LS yang **sedang hangat** untuk *part* tersebut (no-op jika LS sedang tidur).
  - **5 Operasi Read-Only**: `document_symbols`, `definition`, `references`, `implementations`, `diagnostics`.
  - **3–4 Bahasa Awal (Bring-Your-Own-LS)**: Go (`gopls`), TypeScript/JS (`typescript-language-server`), Python (`basedpyright-langserver` / `pyright-langserver`), Rust (`rust-analyzer`).

### Sengaja Ditunda (Non-Goals v1)
- Operasi tulis/mutasi via LSP (`rename_symbol`, `WorkspaceEdit`, `codeAction`) — ditunda sampai read-only terbukti stabil di produksi.
- Auto-download binary language server (tetap serahkan ke `$PATH` user atau Serena MCP).
- Bahasa kompleks seperti Java JDTLS / C# Roslyn / PHP Intelephense (tetap pakai Serena MCP `lazy_readonly`).

---

## 4. Risiko Utama & Mitigasi Wajib Saat Implementasi Nanti

| Risiko | Mitigasi |
| :--- | :--- |
| **False empty saat cold-start** (LS menjawab `[]` sebelum indexing selesai) | Tunggu `$/progress` end dengan timeout terukur; jika timeout, kembalikan pesan status + fallback `repomap` (jangan kembalikan `[]` diam-diam). |
| **Stale index setelah edit/undo** | Emit `didChange`/`didSave` dengan monotonic document version dari hook write/undo hanya ke LS yang aktif. |
| **Kebocoran `.tether/ignore`** | Filter ulang setiap URI pada hasil LSP via `mount.AuthorizePath` sebelum diteruskan ke LLM. |
| **Zombie process / RAM leak di Multi-Workspace** | Idle timer (default 5 menit), batas maksimal LS aktif per server (LRU eviction), process-group termination saat `WorkspaceSlot.close()` / `Server.Shutdown()`. |
| **Bug kolom UTF-16 vs UTF-8** | Helper konversi terpusat + unit test khusus baris ber-emoji/Unicode. |

---

## 5. Urutan Implementasi yang Disarankan (Setelah Pagination & Update Check)

1. Ekspos tool simbol ringan langsung dari pure-Go `internal/repomap` (0-dependency, langsung bekerja untuk semua bahasa).
2. Bangun kerangka `internal/lsp` (`PartResolver`, `Manager` lazy + idle evict, JSON-RPC transport, UTF-16 codec) dengan fake LSP server di unit test.
3. Hubungkan `gopls` dan `typescript-language-server` (read-only) + integrasi filter `mount.Engine` & `didSave` hook.
4. Uji coba di repo monorepo (termasuk repo `tether` sendiri: `tether/` Go + `tether/web/` TS/Svelte).
