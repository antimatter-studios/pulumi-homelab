# w382: does writing the Pulumi state serialize a deployment?

Nothing live was changed or deployed. The live store was not written. The real state size
was read (size only) from the homelab's own backup copy of the state, and the run 13522 job
log was read through the Gitea API (no secrets printed).

## Real state and the pipeline

- Store listing (`find /var/backups/pulumi/homelab-server ... -printf '%s %p'`, sizes only):
  `homelab.json.zst` **41,555,665 bytes (39.6 MiB)**, `homelab.json.zst.bak` 41,555,644 B,
  `homelab.json.bak` 39,788,224 B (38.0 MiB uncompressed); `pi.json` 17,449,509 B.
- Run 13522 job 43874 log: `homelab Pulumi state backup complete in 22s` (21:59:06, the
  off-site rclone copy of that state), `49 updated, 732 unchanged, Duration: 27m1s`
  (22:27:54). The apply shown in w363 ran 22:03:26–22:24:21 = **1255 s / 49 updates ≈
  25.6 s per update**, with silent gaps of 10–30 s. No line times one state write directly.

## Measurement

Made-up provider `w367:index:Thing` (Create/Update sleep 100 ms, 40 resources, 500 KB pad
each), Pulumi v3.278.0, local S3 mock (`slow_s3.py`) with a delay on every mutating S3
request (PutObject and multipart initiate+complete). The resulting state is the real size
class (~41 MB; the mock state has 40 resources with 20 MB of pad). Program generator:
`gen_program.py`; log summariser: `metrics.py`.

| Case | Updates | Whole `pulumi up` | Largest number at once | Largest gap / notes |
|---|---:|---:|---:|---|
| w367 1.7 MB local `file://` state | 40 | 2.08 s (0.65 s update span) | 40 | 23 ms start spread (no serialization) |
| mock store, **0 s** per write | 40 | **33.8 s** | **1** | 13.9 s total span, 0.38 s idle gap; 82 checkpoint saves / 704 PUTs |
| mock store, **2 s** per write | 40 | **428.0 s** | **1** | 194.9 s update span, **10.9 s** max idle gap |
| mock store, **10 s** per write | 4 | **240.5 s** | **1** | 61.1 s update span, **20.3 s** max idle gap; 10 saves |
| mock store, 10 s per write, 40 updates | 40 | **~28 min (extrapolated)** | 1 | 10 saves for 4 updates, 82 saves for 40 updates |

Why: Pulumi writes a checkpoint about twice per changed resource (82 saves for 40
updates = 2 per update + 2; 10 saves for 4 updates = 2 per update + 2), each ~42 MB.
The engine waits for each checkpoint save before dispatching the next step, so with a
slow store even delay 0 over a localhost store runs updates one at a time
(`max_concurrent=1`). A 2 s write gives a 10.9 s idle gap; a 10 s write gives a 20.3 s
gap. This matches the 10–30 s silent gaps and ~25 s/update of run 13522.

## What would help (each measured or derived from measurement)

| Option | Measured gain | Price |
|---|---|---|
| Fewer changed resources per release | 4 updates took 4.0 min at 10 s/write vs ~28 min for 40; 82→10 checkpoint saves. Measured directly. | Requires not restarting/rewriting unchanged units (the 49-unit brain release does this today) — an app change, not yet done. |
| Smaller state | 1.7 MB local file state ran 40 updates concurrently (40 at once, 0.65 s span) vs 41.5 MB store serialized (1 at once, 14 s even at 0 delay). | Trimming recorded file contents/large inputs loses Pulumi's ability to detect drift/change on them; needs care. |
| `PULUMI_SKIP_CHECKPOINTS` | Removes the intermediate checkpoint saves: 82 saves per 40 updates → final save only (write count measured; not run with the env var). Most of the ~28 min is these saves. | When a run is cut off, pending/completed steps are not checkpointed; stack may hold pending operations or miss applied steps. Must confirm and run `pulumi refresh`; an interrupted release can re-run or be ambiguous. |
| Nearer store | Small: localhost mock at 0 s delay still serialized (`max_concurrent=1`) and took 14 s span for 40 MB checkpoints because writing/serializing the state, not network distance, is the blocker. | Moving/changing Garage/state store is operational risk for little gain while the state is 42 MB. |

Recommendation (no change made): first reduce the number of changed resources per release
(biggest measured gain); consider `PULUMI_SKIP_CHECKPOINTS` only with a refresh-after-cut-off
rule; shrink the state only after that; moving the store is not worth it.
