# Spesifikasi & Implementasi: Live Activity Telemetry & Non-Blocking Loop Warning (`stuck_detection`)

Status: **IMPLEMENTED (`v0.4.0`)**
Scope: `tether/internal/harness/stuck.go`, `tether/internal/harness/runner.go`, `tether/internal/harness/crew.go`, `tether/internal/harness/turn_summary.go`, `tether/internal/tui/update.go`, `tether/internal/webui/workspace_manager.go`, `tether/internal/webui/api.go`, `tether/internal/webui/sse.go`, `tether/web/src/*`
Tujuan:
1. User selalu melihat **prompt apa yang sedang berjalan** dan **aksi nyata apa yang sedang dilakukan agen** (`turn.activity` / `crew.activity`), dengan trigger stall warning per fase bila diam tanpa aktivitas.
2. Guardrail loop (`stuck_detection`) menggunakan **deteksi stagnasi & siklus osilasi (`A→B→A→B`) dengan eskalasi warning bertahap** (Tier 1 in-turn warning → Tier 2 soft pause non-blocking + tail nudge via `pendingTailNotices`), tanpa step-cap `max_steps` dan tanpa hard-lock di mode interaktif; sementara Crew worker (`MessageCrew`) auto-abort & langsung melepas lease lock.

---

## 1. Ringkasan Masalah

Saat ini, ketika agen memanggil tool yang **sama persis** (nama + argumen + output) sebanyak
`defaultStuckRepeatLimit = 3` kali berturut-turut, harness menghentikan loop dan mengembalikan
error:

```
stuck_detection: aborted after 3 identical repetitions of run_command
```

Perilaku ini **benar secara teknis** (mencegah infinite loop), tetapi **terasa memblokir** bagi user:

- Turn berakhir dengan `✖ stuck_detection: ...` (REPL) atau event `chat.error` (Web UI).
- User harus **mengetik ulang prompt** untuk melanjutkan; konteks percakapan terasa "putus".
- Tidak ada penjelasan *apa* yang berulang, *mengapa*, dan *apa* langkah lanjutannya.
- Di Web UI, `chat.error` tidak membawa saran pemulihan, sehingga user bingung apakah sesi rusak.

Intinya: **guardrail-nya sudah tepat, tapi UX pemulihannya belum ada.** User tidak boleh
dipaksa "restart" hanya karena agen sempat looping.

---

## 2. Analisis Kebutuhan (Requirement Analysis)

### 2.1 Aktor & Skenario
| Aktor | Skenario | Ekspektasi |
|-------|----------|------------|
| User REPL (TUI) | Agen loop `run_command` yang gagal berulang | Tetap di prompt, dapat ringkasan + saran, bisa langsung lanjut |
| User Web UI | Turn berhenti karena `stuck_detection` | Melihat notice jelas + tombol "Lanjutkan / Ubah arahan", sesi tidak dianggap error fatal |
| Crew / subagent | Worker loop | Dihentikan bersih, lease dilepas, tidak menggantung sesi induk |
| Developer | Debugging | Mendapat sinyal terstruktur (tool apa, argumen apa, output apa) |

### 2.2 Kebutuhan Fungsional (FR)
- **FR-1 — Non-blocking turn end**: `stuck_detection` harus diperlakukan sebagai *soft stop*
  (turn selesai dengan status `paused`/`recovered`), bukan *hard error* yang memaksa user retype.
- **FR-2 — Auto-resume / continue affordance**: Setelah soft stop, user cukup mengetik
  `continue`/`lanjutkan` (atau klik tombol di Web UI) untuk melanjutkan **tanpa** kehilangan konteks.
- **FR-3 — Diagnostic notice**: Notice harus menyebutkan tool yang berulang, ringkasan argumen
  (dipotong), dan jumlah pengulangan — bukan sekadar nama tool.
- **FR-4 — Corrective nudge ke model**: Sebelum abort, suntikkan pesan korektif ke `messages`
  agar model tahu ia mengulang dan diminta mengubah strategi (mis. "jangan ulangi perintah yang
  sama; baca error lalu perbaiki kode").
- **FR-5 — Preserve history**: `r.history` harus tetap utuh (append-only, tanpa orphan tool_call)
  sehingga `continue` benar-benar melanjutkan, bukan memulai ulang. *(Sudah sebagian dipenuhi —
  lihat test `TestStuckDetectionAppendsAllToolOutcomesAndHashesFullOutput`.)*
- **FR-6 — Web UI recovery event**: `chat.error` untuk `stuck_detection` diganti/dilengkapi
  `chat.paused` dengan payload `{reason, tool, hint, resumable:true}`.

### 2.3 Kebutuhan Non-Fungsional (NFR)
- **NFR-1 — Backward compatible**: Entry point non-interaktif (hook, JSON-RPC, one-shot CLI)
  tetap menerima `error` agar otomasi tidak diam-diam "sukses".
- **NFR-2 — Deterministik & teruji**: Perubahan harus lulus test stuck-detection yang ada
  (`failover_stream_test.go`) tanpa regresi orphan tool_call.
- **NFR-3 — Tidak menambah loop baru**: Mekanisme resume tidak boleh membuka celah infinite loop
  (batasi jumlah auto-resume per turn, mis. 1–2x).
- **NFR-4 — Observability**: Emit event terstruktur agar Web UI & log bisa menampilkan alasan.

### 2.4 Batasan (Constraints)
- `defaultStuckRepeatLimit` tetap 3 (jangan longgarkan tanpa alasan kuat).
- Signature tetap berbasis hash penuh (argumen + output) — jangan potong output (sudah diperbaiki
  di test, jangan regresi).
- Tidak boleh mengubah kontrak `Run(ctx, prompt) (string, error)` secara breaking; tambahkan
  varian/opsi baru.

---

## 3. Desain Solusi (Usulan)

### 3.1 Klasifikasi Error: Soft Stop vs Hard Error
Perkenalkan tipe error terstruktur agar pemanggil bisa membedakan:

```go
// internal/harness/runner.go
type StuckError struct {
    Tool      string
    Repeat    int
    ArgsBrief string // argumen dipotong ~120 char
    Resumable bool   // true untuk stuck_detection
}
func (e *StuckError) Error() string {
    return fmt.Sprintf("stuck_detection: aborted after %d identical repetitions of %s", e.Repeat, e.Tool)
}
```

`errors.As(err, &StuckError{})` → pemanggil tahu ini *recoverable*.

### 3.2 Corrective Nudge Sebelum Abort (FR-4)
Sebelum `return`, suntikkan satu pesan `user`/`system` korektif ke `messages` **dan** `r.history`:

```
[TETHER HARNESS NOTICE] Kamu mengulang tool `run_command` dengan argumen & output identik
3x. JANGAN ulangi perintah yang sama. Baca error terakhir, ubah perintah/argumen, atau
perbaiki kode penyebabnya. Jika butuh arahan user, ajukan pertanyaan spesifik.
```

Ini memberi model kesempatan "self-correct" pada `continue` berikutnya.

### 3.3 Soft Stop di REPL (FR-1, FR-2)
Di `RunInteractive` (runner.go ~L1947), bedakan outcome:

```go
res := runTurn(r, ctx, line)
var se *StuckError
if errors.As(res.err, &se) && se.Resumable {
    fmt.Fprintf(out, "⏸ %s\n", se.Error())
    fmt.Fprintf(out, "   %s\n", ui.Dim("Ketik 'continue' untuk melanjutkan, atau beri arahan baru."))
    // outcome = "paused", bukan "failed"
} else if res.err != nil {
    fmt.Fprintf(out, "✖ %v\n", res.err)
}
```

`runTurn`/`DoneRule` menambah outcome `paused` (warna kuning, bukan merah).

### 3.4 Soft Stop di Web UI (FR-6)
Di `server.go` (~L719), ganti cabang error:

```go
if err != nil {
    var se *harness.StuckError
    if errors.As(err, &se) && se.Resumable {
        s.hub.Publish("chat.paused", map[string]any{
            "thread_id": activeThread, "turn_id": turnID,
            "reason": "stuck_detection", "tool": se.Tool,
            "hint": "Ketik 'continue' atau ubah arahan.", "resumable": true,
        })
    } else {
        s.hub.Publish("chat.error", map[string]any{...})
    }
}
```

Frontend (`web/src/lib/store.svelte.ts`) menangani `chat.paused` → tampilkan banner kuning +
tombol "Lanjutkan" yang mengirim prompt `continue`.

### 3.5 Guard Anti-Loop untuk Resume (NFR-3)
Tambahkan counter `autoResumeCount` per turn (maks 2). Jika `continue` memicu `stuck_detection`
lagi dengan signature sama, eskalasi ke hard error + saran eksplisit ke user.

---

## 4. Rencana Implementasi (Fase)

| Fase | Perubahan | File | Test |
|------|-----------|------|------|
| **1** | `StuckError` + `errors.As` + corrective nudge | `runner.go` | unit: error type & nudge ter-append |
| **2** | Soft stop REPL + outcome `paused` | `runner.go`, `turn_summary.go` | REPL: prompt tetap hidup, `continue` resume |
| **3** | `chat.paused` event + banner Web UI | `server.go`, `web/src/lib/store.svelte.ts` | e2e: event & tombol resume |
| **4** | Guard `autoResumeCount` | `runner.go` | test: 2x resume lalu hard error |
| **5** | Docs & observability | `docs/*`, log | — |

---

## 5. Kriteria Penerimaan (Acceptance Criteria)

- [ ] `stuck_detection` di REPL menampilkan `⏸ paused` + hint, prompt tetap aktif.
- [ ] Mengetik `continue` setelah paused melanjutkan konteks (bukan restart), tanpa orphan tool_call.
- [ ] Web UI menerima `chat.paused` (bukan `chat.error`) dan menampilkan tombol "Lanjutkan".
- [ ] Entry point non-interaktif tetap menerima `error` (backward compatible).
- [ ] `TestStuckDetectionAppendsAllToolOutcomesAndHashesFullOutput` tetap lulus.
- [ ] Auto-resume dibatasi (≤2x) lalu eskalasi ke hard error.
- [ ] Notice menyebut tool + ringkasan argumen + jumlah pengulangan.

---

## 6. Risiko & Mitigasi

| Risiko | Mitigasi |
|--------|----------|
| Resume membuka infinite loop baru | Guard `autoResumeCount` + signature sama → eskalasi |
| Otomasi menganggap paused = sukses | `StuckError` tetap `error`; hanya UI yang memperlakukannya lembut |
| Frontend belum kenal `chat.paused` | Fallback: perlakukan sebagai `chat.error` sampai UI di-deploy |
| Nudge membingungkan model kecil | Nudge singkat, imperatif, satu paragraf |

---

## 7. Alternatif yang Dipertimbangkan

1. **Naikkan limit ke 5** — ditolak: hanya menunda, tidak menyelesaikan UX.
2. **Auto-retry transparan tanpa notice** — ditolak: menyembunyikan masalah, user tak belajar.
3. **Soft stop + resume (usulan ini)** — dipilih: menjaga guardrail, memulihkan UX.

---

## 8. Pertanyaan Terbuka

- **Terverifikasi**: `continue`/`lanjutkan` BUKAN slash-command khusus. Ia hanya prompt biasa yang
  "melanjutkan" karena `r.history` dipertahankan (lihat jalur pause max-steps di `runner.go`
  L1084–1094). Artinya mekanisme resume **sudah ada**; yang kurang hanyalah (a) `stuck_detection`
  memakai jalur yang sama (soft stop, bukan hard error), dan (b) notice/hint yang jelas.
- Apakah Crew worker perlu perlakuan khusus (abort bersih + lepas lease) saat `stuck_detection`?
- Perlu konfigurasi `stuck_repeat_limit` di `project_settings`?
