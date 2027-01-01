# Reading performance

[MAIL](../README.md) starts a new, authenticated iCloud connection when you open a favorite. This makes the first inbox load sensitive to the network. MAIL keeps recently used message data in memory for the active session. It has no persistent mailbox cache.

## What changed in 1.16

- The first ten messages become clickable while the rest of the page fills in. Large attachment lists can arrive later. Opening a message early keeps that selection as new rows appear.
- During an inbox check, a recent message can reopen from memory while the server returns flags. A missing flag, changed message sequence or stale selection falls back to a fuller check.
- Search and navigation can reuse a mailbox list fetched within the last minute. A new search still runs on the server. Opening an existing folder can skip a second directory listing.
- A large embedded photo can travel separately from the HTML. This lets the reader display the text before decoding the photo. The local transfer is bound to the reading session and uses a no-store response.
- Prefetching uses IMAP `BODY.PEEK` and leaves remote pictures alone until the message is opened. The message cache holds at most 30 messages and 12 MiB for up to five minutes. Bodies over 3 MiB bypass this cache.

## Measurements

The table shows median elapsed milliseconds from alternating runs of the 1.15.0 and 1.16.0 application code in Chromium on Linux. These are simulated mailbox tests with generated messages. They do not measure a live iCloud account or include Windows and Edge startup. Smaller numbers mean less waiting.

| Action | Runs per version | 1.15.0 | 1.16.0 |
| --- | ---: | ---: | ---: |
| First clickable rows, separate capability request | 6 | 684.5 | 699 |
| All 30 rows, same inbox | 6 | 761 | 718 |
| First clickable rows, capabilities returned at login | 6 | 816 | 764.5 |
| All 30 rows, same inbox | 6 | 901 | 786 |
| Open the newest message while loading a large attachment list | 4 | 318 | 140.5 |
| All 30 rows with that attachment list | 4 | 982 | 674 |
| First ordinary message, visible body | 8 | 169.5 | 162.5 |
| Open the next prepared message after 360 ms | 8 | 28.5 | 37.5 |
| Reopen a recent message during a refresh | 6 | 370.5 | 37 |
| Complete the refresh | 6 | 264 | 139.5 |
| Search in the current mailbox | 6 | 402.5 | 280.5 |
| Switch to Archive after searching | 6 | 281.5 | 336.5 |
| Search when listing folders takes an extra 350 ms | 6 | 794 | 296.5 |
| Switch to Archive with the same delay | 6 | 709 | 330 |
| Show text above a large embedded photo | 8 | 248.5 | 100.5 |
| Display the photo at its correct proportions | 8 | 248.5 | 230 |
| Prepare a 200-row table for translation | 8 | 345.5 | 271.5 |

The largest improvement was reopening an already viewed message while checking for new mail. First-row timing varied in both directions. For ordinary prepared messages, both versions usually responded within a few frames. The second prepared message took 9 ms longer in this run. The ordinary switch to Archive was 55 ms slower, while a delayed directory listing made the same switch 379 ms faster in 1.16. CPU scheduling and browser frame timing can affect small differences.

## Test conditions

The fixture waits 240 ms for connection setup, schedules replies with 120 ms of latency and transfers data at 4 MiB/s. Ordinary messages contain about 56 KiB of plain text. A separate stress case limits throughput to 768 KiB/s and gives 19 older messages detailed structures with 24 long attachment names each. The test counts every attachment indicator and checks the selected message and unread count. It does not download those attachments.

The photo case uses a generated 1536 × 1024 PNG in a local message. The test checks its size, aspect ratio and a decoded pixel. The local response payload fell from about 6.30 MB to 4.72 MB by avoiding a base64 copy of the image. This measures the transfer from the native host to the browser, separate from iCloud network traffic.

## Reproduce

Follow the [test prerequisites](BUILD.md#local-checks). Use a checkout with the `v1.15.0` tag available. The commands below copy the same measurement fixtures into an isolated export of the old source so both implementations receive identical inputs.

```bash
set -e
base=$(mktemp -d)
mkdir "$base/old"
git archive v1.15.0 | tar -x -C "$base/old"
cp cmd/mail/{picture,startup}_measure_test.go "$base/old"/
(cd "$base/old" && go test -c -tags measure -buildvcs=false -o "$base/prev" .)
go test -c -tags measure -buildvcs=false -o "$base/next" ./cmd/mail
TRIALS=6 python3 -B tools/startup_test.py "$base/prev" "$base/next"
MAIL_MIME=1 TRIALS=4 python3 -B tools/startup_test.py "$base/prev" "$base/next"
TRIALS=8 python3 -B tools/picture_timing.py "$base/prev" "$base/next"
TRIALS=8 python3 -B tools/reader_timing.py "$base/prev" "$base/next"
MAIL_POLL=1 TRIALS=6 python3 -B tools/reader_timing.py "$base/prev" "$base/next"
MAIL_FOLDERS=1 TRIALS=6 python3 -B tools/reader_timing.py "$base/prev" "$base/next"
MAIL_FOLDERS=1 MAIL_SLOW_LIST=1 TRIALS=6 python3 -B tools/reader_timing.py "$base/prev" "$base/next"
python3 -B tools/long_mail_test.py v1.15.0
```

The timing harness runs on loopback. It does not use stored credentials, open a personal mailbox or send email.
