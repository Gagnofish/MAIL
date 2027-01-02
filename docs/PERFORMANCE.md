# Reading and download performance

[MAIL](../README.md) starts a new iCloud connection when you open an Edge favorite. It does not keep an on-disk mailbox cache. A cold start still includes connection setup, authentication, mailbox selection and the first message list.

## Opening the inbox and switching messages in 1.16.6

When you open an Edge favorite, MAIL can send the IMAP sign-in and inbox selection commands in the same round trip. It waits for the server to confirm both commands before requesting any headers. If the server rejects the early selection, MAIL repeats that selection after sign-in. If the connection drops during selection after a successful login, the first inbox request can reconnect once in the usual order. Account setup and resuming an interrupted download use the usual order throughout.

The inbox can show the first rows while the server reports which folder operations it supports. MAIL prepares each preview as its text arrives. On slow connections, a message already in memory no longer takes up the transfer allowance for nearby messages. A click can use an existing reader as soon as it becomes available. An uncached page can load on the main connection while a separate reader finishes previews from the same mailbox. Previewing a message leaves it unread. Opening it marks it as read.

### Results

These are medians in milliseconds from alternating runs of each version using Chromium on Linux and a local IMAP simulator. The clock for a new inbox starts when the native host receives the open request and stops at the first visible rows. Message timings start at the click and stop when the text is visible. Neither test includes Windows startup or launching the Edge extension. The tests used synthetic mail and no real iCloud account.

| Action | Trials per version | 1.16.5 | 1.16.6 |
| --- | ---: | ---: | ---: |
| Show the inbox at 120 ms round trip | 7 | 784 | 750 |
| Show the inbox at 280 ms round trip | 7 | 1,517 | 1,203 |
| Open the newest message immediately at 120 ms | 7 | 123 | 115 |
| Open the newest message immediately at 280 ms | 7 | 316 | 334 |
| Open the second 56 KiB message at 28 KiB/s per connection | 5 | 2,647 | 2,533 |
| Switch to a nearby message after 360 ms | 5 | 41 | 35 |
| Return to the first message from memory | 5 | 31 | 28 |
| Go to the next page immediately | 5 | 322 | 211 |
| Open the first message there | 5 | 142 | 150 |
| Return to the previous page | 5 | 54 | 44 |

The clearest result was a faster inbox on a high-latency connection. A shorter wait for the list can leave more of the first message in flight when you click. In this run, the click on the newest message at 280 ms and the first click on page two took slightly longer. Browser scheduling also affects the measurements. A separate run under load had slower results for the 120 ms inbox and immediate paging, so those gains are less certain.

The [page overlap test](../cmd/mail/page_overlap_test.go) keeps an unrelated preview blocked until navigation finishes. The [sign-in tests](../cmd/mail/inbox_test.go) check ordering, slow replies, rejected commands and disconnections. These checks do not rely on small differences in browser times.

### Reproduce the comparisons

Use the [local prerequisites](BUILD.md#local-checks) in a 1.16.6 checkout. Each version uses its own sign-in code with the same simulated connection and mail data.

```bash
set -e
base=$(mktemp -d)
mkdir "$base/old"
git archive v1.16.5 | tar -x -C "$base/old"
(cd "$base/old" && go test -c -tags measure -buildvcs=false -o "$base/before" ./cmd/mail)
go test -c -tags measure -buildvcs=false -o "$base/after" ./cmd/mail
(
  export MAIL_CAPS=inline MAIL_FIRST=1 TRIALS=7
  python3 -B tools/startup_test.py "$base/before" "$base/after"
  MAIL_HIGH_LATENCY=1 python3 -B tools/startup_test.py "$base/before" "$base/after"
  export TRIALS=5
  MAIL_INBOX_KIB_S=28 MAIL_FIRST_UID=64 python3 -B tools/startup_test.py "$base/before" "$base/after"
  python3 -B tools/reader_timing.py "$base/before" "$base/after"
  MAIL_PAGE_WAIT=0 python3 -B tools/reader_timing.py "$base/before" "$base/after"
)
```

## Reading and downloading in 1.16.5

### What changed

MAIL now gives the first message priority when the rest of the inbox arrives slowly. It can combine both batches of rows when they arrive within 5 ms of each other. The initial response can go out while the server is still advertising folder features. Folder counts and attachment icons can update the visible page without discarding a read already in progress. Reading ahead uses smaller groups after a slow transfer.

MAIL checks the actual MIME headers before leaving a document on the server. This covers ordinary PDFs without a disposition and common document or archive files sent with a generic binary type and a Content-ID. Potential inline images stay available to the message. A lazy image can use its alternate URL when the original source is missing or a one-pixel GIF. The reader defers images used only by inactive picture sources or media-specific style sheets until the corresponding layout applies.

When you click an attachment, the tab suspends speculative body requests. Explicit reads and mailbox refreshes still work. A slow additional sign-in can overlap as many as three transfer windows. The client measures different connections separately and assigns smaller ranges to slower readers. It uses the same per-file limit of three read-only connections and at most 256 KiB of out-of-order buffering. When the server allows TLS resumption, follow-up readers can reuse a TLS session ticket held in memory for the same account generation. Each still signs in to IMAP and verifies the selected mailbox.

The client can reconnect once after losing a socket before or during a range. The next request starts at the first missing encoded byte. A mismatched response or missing final confirmation fails the download. A recent successful single-reader transfer over 512 KiB/s lets the same connection skip a second speed probe for 30 seconds.

### Results

Tests used Chromium on Linux, a local IMAP simulator, synthetic mail and 120 ms round trips unless otherwise noted. These timings exclude Windows startup and the Edge extension handoff. They do not predict speeds for a particular Apple account or proxy.

Each download used an 8 MiB generated file. A per-connection cap of 28 KiB/s before decoding gives about 20.4 KiB/s of file data per connection. Each run switched messages during the download, verified every saved byte and checked that the IMAP ranges covered the encoded part exactly once. Times are single runs from click to completed browser download.

| Simulated connection | 1.16.4 | 1.16.5 |
| --- | ---: | ---: |
| Additional reader sign-in delayed by 2.8 s | 401.3 s | 146.3 s |
| First connection interrupted after 21,001 encoded bytes | 401.7 s | 146.3 s |
| Second reader limited to 19 KiB/s | 208.4 s | 162.7 s |

With all connections sharing a single 28 KiB/s limit, the transfer took 401.6 seconds. The extra reader stopped after the trial. On a separate run with 260 ms round trips, a folder switch and a connection interrupted inside a secondary range, the saved file matched all 8 MiB in 149.7 seconds.

The inbox measurements below are median times from an immediate click to visible text over three alternating runs per version. The simulated inbox delivered 28 KiB/s per connection. The first three plain messages were about 56 KiB each. The separate document case used a short message with a large PDF. The test rejected any attempt to retrieve that PDF while opening the message.

| First selection after opening MAIL | 1.16.4 | 1.16.5 |
| --- | ---: | ---: |
| Newest plain message | 2.10 s | 2.13 s |
| Second plain message | 6.00 s | 2.65 s |
| Third plain message | 4.25 s | 2.66 s |
| Newest message with the PDF | 4.22 s | 0.24 s |

Across these 12 trials per version, the first inbox rows appeared after a median of 0.78 s in 1.16.4 and 0.84 s in 1.16.5. Timing varied from run to run. The clearest gains came after clicking a message.

### Reproduce the comparisons

Use the [local prerequisites](BUILD.md#local-checks) in a 1.16.5 checkout. Both test binaries use the same simulator.

```bash
set -e
base=$(mktemp -d)
mkdir "$base/old"
git archive v1.16.4 | tar -x -C "$base/old"
cp cmd/mail/startup_measure_test.go "$base/old/cmd/mail/"
(cd "$base/old" && go test -c -tags measure -buildvcs=false -o "$base/before" ./cmd/mail)
go test -c -tags measure -buildvcs=false -o "$base/after" ./cmd/mail
(
  export TRIALS=1 MAIL_DOWNLOAD_WAIT=0 MAIL_DOWNLOAD_SWITCH=1 MAIL_ATTACHMENT_KIB_S=28
  MAIL_EXTRA_DIAL_MS=2800 python3 -B tools/download_timing.py "$base/before" "$base/after"
  MAIL_BREAK_WIRE=21001 python3 -B tools/download_timing.py "$base/before" "$base/after"
  MAIL_SECOND_KIB_S=19 python3 -B tools/download_timing.py "$base/before" "$base/after"
  MAIL_SHARED_KIB_S=28 MAIL_DOWNLOAD_REFRESH=1 python3 -B tools/download_timing.py "$base/after"
  MAIL_RTT_MS=260 MAIL_DOWNLOAD_SWITCH=folder MAIL_BREAK_SEGMENT=21001 \
    python3 -B tools/download_timing.py "$base/after"
)
(
  export TRIALS=3 MAIL_CAPS=inline MAIL_FIRST=1 MAIL_INBOX_KIB_S=28
  for uid in 65 64 63
  do
    MAIL_FIRST_UID="$uid" python3 -B tools/startup_test.py "$base/before" "$base/after"
  done
  MAIL_FILE=1 python3 -B tools/startup_test.py "$base/before" "$base/after"
)
```

## Slow attachments in 1.16.4

The default local reader can use up to three read-only IMAP connections for one large attachment. The browser still makes one download request. MAIL keeps the inbox connection available when a separate file reader can sign in.

- After you click a file, MAIL starts with the first 64 KiB of an eligible MIME part of at least 2 MiB on the wire. Those bytes go straight into the file. No attachment bytes are fetched to test your connection before you click.
- If the initial range takes at least 700 ms, MAIL tries a second reader while the first keeps downloading. It measures two rounds and keeps the new reader only if aggregate throughput improves by more than 20%. It applies the same test before keeping a third reader.
- A shared bottleneck usually sends MAIL back to one reader. A refused login leaves the existing readers in place. On a fast connection the initial measurement can cost one extra round trip. If the first read-only session is still signing in, large downloads wait up to three seconds for it before using the main connection.
- Each connection reads a different range. MAIL checks the account, folder generation, message identifier, section, position, length and server result. Up to 256 KiB of out-of-order data waits in memory for the earlier bytes. A single decoder handles the combined stream. The extra readers close when the transfer ends.
- The displayed speed uses decoded bytes over roughly the last 16 seconds. The server transfers additional Base64 encoding and line breaks. At a sustained 20 KB/s of file data, 8 MB takes about 6 minutes 40 seconds.

### Measurements

Each slow test downloaded an 8 MiB sample with Chromium on Linux and a local IMAP simulator. A 28 KiB/s wire limit yields about 20.4 KiB/s of file data per connection. The round trip was 120 ms. The test compared every saved byte and verified that the requested ranges covered the encoded file exactly once. Results are individual runs. Real iCloud speeds depend on the server and network route.

| Simulated limit | Version | Time to save | Peak file readers |
| --- | --- | ---: | ---: |
| 28 KiB/s per connection | 1.16.3 | 400.9 s | 1 |
| 28 KiB/s per connection | 1.16.4 | 145.4 s | 3 |
| Same limit, switch folders and interrupt a range | 1.16.4 | 145.7 s | 3 |
| 28 KiB/s shared by all connections | 1.16.4 | 401.7 s | 2 during the trial, then 1 |

In the per-connection test the new version cut elapsed time by about 64%. When the connections shared the same cap, total throughput stayed near the single-connection rate. Small attachments, the extension-only fallback reader, portable mode and original-message downloads do not use parallel ranges.

### Reproduce the slow tests

Use the [local prerequisites](BUILD.md#local-checks) in a 1.16.4 checkout. The test harness uses generated data and does not connect to a real mailbox.

```bash
set -e
base=$(mktemp -d)
mkdir "$base/old"
git archive v1.16.3 | tar -x -C "$base/old"
cp cmd/mail/startup_measure_test.go "$base/old/cmd/mail/"
(cd "$base/old" && go test -c -tags measure -buildvcs=false -o "$base/before" ./cmd/mail)
go test -c -tags measure -buildvcs=false -o "$base/after" ./cmd/mail
export TRIALS=1 MAIL_DOWNLOAD_WAIT=0 MAIL_DOWNLOAD_SWITCH=1
MAIL_ATTACHMENT_KIB_S=28 python3 -B tools/download_timing.py "$base/before" "$base/after"
MAIL_SHARED_KIB_S=28 python3 -B tools/download_timing.py "$base/after"
MAIL_ATTACHMENT_KIB_S=28 MAIL_DOWNLOAD_SWITCH=folder MAIL_BREAK_WIRE=7077833 \
  python3 -B tools/download_timing.py "$base/after"
```

## Attachment downloads in 1.16.3

For a large attachment that iCloud lists separately from the message body, the local reader can now request the entire MIME part once. MAIL decodes the data as it arrives. Edge receives binary data through the existing authenticated local connection. In the 8 MiB example below, the number of IMAP file requests fell from 11 to 1 and the number of browser download requests fell from 22 to 1. The amount of data transferred from the mail server stayed the same.

We alternated five runs per version in Chromium on Linux using a local IMAP simulator. Each run opened a generated message, started the download and selected another message 60 ms later. The test checked the saved file byte for byte. These are median times in milliseconds. Live iCloud, Windows and individual network routes may produce different results.

| Simulated network and action | 1.16.2 | 1.16.3 |
| --- | ---: | ---: |
| 120 ms round trip, 4 MiB/s · first visible progress | 518 | 168 |
| Same connection · display the next message | 430 | 40 |
| Same connection · save the 8 MiB file | 5,448 | 3,099 |
| 220 ms round trip, 16 MiB/s · first visible progress | 525 | 568 |
| Same connection · display the next message | 463 | 26 |
| Same connection · save the 8 MiB file | 6,645 | 1,416 |

The first case waited 1.8 seconds between opening the message and clicking the file. The second clicked immediately. A read-only connection that is still signing in can delay the first progress update. MAIL waits up to one second for that connection so the inbox can remain available during the transfer. If only the main connection is available, a background inbox refresh waits for the download.

The fast path covers eligible deferred parts up to 20 MiB on the wire. A server that rejects the request before any data reaches Edge can fall back to the original smaller requests. The extension-only reader, portable mode, original message downloads and forwarding still use the existing transfer protocol.

If the connection drops partway through a file, MAIL can retry once from the last received wire byte. It rechecks the account, mailbox generation, message UID and part offset before continuing with the same MIME decoder. Edge only receives a completed file after a successful server response. Closing the tab ends the transfer. The browser controls the final save location.

### Reproduce the download comparison

Run these commands from a 1.16.3 checkout with the [browser test dependencies](BUILD.md#local-checks). Both builds use the same generated file and IMAP simulator. The measurement code runs only in a test binary built with the `measure` tag.

```bash
base=$(mktemp -d)
mkdir "$base/old"
git archive v1.16.2 | tar -x -C "$base/old"
cp cmd/mail/startup_measure_test.go "$base/old/cmd/mail/"
(cd "$base/old" && go test -c -tags measure -buildvcs=false -o "$base/before" ./cmd/mail)
go test -c -tags measure -buildvcs=false -o "$base/after" ./cmd/mail
MAIL_DOWNLOAD_SWITCH=1 TRIALS=5 python3 -B tools/download_timing.py "$base/before" "$base/after"
MAIL_RTT_MS=220 MAIL_RATE_MIB=16 MAIL_DOWNLOAD_WAIT=0 MAIL_DOWNLOAD_SWITCH=1 TRIALS=5 \
  python3 -B tools/download_timing.py "$base/before" "$base/after"
```

To test a slow download with an interruption, use one of the following commands. The first switches folders, the second forces the main connection and refreshes the inbox during recovery. Each takes more than ten minutes. The test checks that the resumed request starts at the interruption point.

```bash
TRIALS=1 MAIL_DOWNLOAD_WAIT=0 MAIL_DOWNLOAD_SWITCH=folder MAIL_ATTACHMENT_KIB_S=12 MAIL_BREAK_WIRE=7077833 \
  python3 -B tools/download_timing.py "$base/after"
TRIALS=1 MAIL_DOWNLOAD_WAIT=0 MAIL_DOWNLOAD_SWITCH=1 MAIL_PRIMARY_ONLY=1 MAIL_DOWNLOAD_REFRESH=1 \
  MAIL_ATTACHMENT_KIB_S=16 MAIL_BREAK_WIRE=5912371 python3 -B tools/download_timing.py "$base/after"
```

## High-latency connections in 1.16.2

When the newest message is large enough to read in parts, a slow connection can take longer than 200 ms to return its structure. In 1.16.1, the folder listing could then get ahead of the text. MAIL now times the first summary fetch and allows up to twice that time for the structure request, with a minimum timeout of 200 ms and a maximum of 600 ms. The request can proceed immediately when the structure arrives. The timeout applies only to the folder listing. It never blocks the first inbox rows.

This trade-off gives the reader priority. On a slow server, the folder list can appear up to 400 ms later than before. Ordinary messages use the same path as 1.16.1. The transfer limits and read flags are unchanged.

To reproduce the slow connection, use the measurement setup below with 1.16.1 and 1.16.2 and add `MAIL_HIGH_LATENCY=1` to the PDF test. It sets the simulated round trip to 280 ms and the transfer rate to 1 MiB/s. The measurements in the table below are for the previous comparison.

## What changed in 1.16.1

- **MAIL prepares the first message earlier.** The newest ten rows load separately from the rest of the page. A message of up to 256 KiB at the top of the list can get ahead of folder discovery. The initial body transfer budget stays at 384 KiB.
- **Large files can wait.** For a first message of at least 512 KiB, MAIL checks the MIME structure separately. If the display parts fit the remaining budget, it requests just those parts, the message header and the MIME headers. The folder list waits at most 200 ms for that request to start. A failed speculative read never triggers a full attachment download.
- **The next page can use a gap between background transfers.** Once the server has identified its first message, MAIL can include that message in a small, already planned read. The additional message must fit within the transfer caps. This optimization skips slow transfers.
- **iCloud still determines which messages match a search.** MAIL checks the flags and positions of up to 30 recent rows while the search runs. A full match can use the existing senders and subjects. Clearing the search can restore a verified page for the rest of its original 60-second lifetime.
- **Selecting a message starts its download before Edge removes the previous message.** On an open message with up to five external images, their requests can start while Edge prepares the layout. Remote images are never requested by list prefetch.

Prefetch uses IMAP `BODY.PEEK`, which leaves the read flag alone. The raw message cache holds up to 30 messages and 12 MiB per active connection for up to five minutes. Bodies larger than 3 MiB bypass that cache. Search, navigation and the reader check the selected account and mailbox generation before reusing data.

## Measurements

The table shows median times in milliseconds. We ran each test six times per version and the ordinary inbox test 18 times per version. The tests alternate 1.16.0 and 1.16.1 in Chromium on Linux using a local IMAP simulator and generated messages. They do not include Windows startup, the Edge extension handoff or a live iCloud account.

| Action | 1.16.0 | 1.16.1 |
| --- | ---: | ---: |
| Open a 171 KiB first message with slow folder discovery | 616.5 | 146 |
| Open the message text above an 8 MiB PDF with slow folder discovery | 559.5 | 242 |
| Go to the next page | 189 | 26 |
| Open the first message on that page | 147 | 46.5 |
| Return to the previous page | 38.5 | 39.5 |
| Search for four recent messages | 272.5 | 166 |
| Clear the search and restore the inbox | 274 | 24 |
| Reopen a prepared message during refresh | 28.5 | 55.5 |
| Complete that refresh | 141.5 | 163 |
| Open the next prepared message | 39 | 35 |
| Return to a recent message during another download | 24 | 25 |
| Show the text above a large embedded photo | 177 | 180.5 |
| Display that photo at its correct proportions | 398 | 353 |
| First clickable rows in an ordinary inbox | 714 | 717.5 |
| All 30 rows in the same inbox | 727 | 768.5 |
| Open the first ordinary message | 124 | 117.5 |

The largest changes applied to messages that used to wait behind folder discovery, and to a page that the client could prepare in advance. Opening an ordinary inbox was similar in both versions. The first rows took 3.5 ms longer to become clickable, the complete 30-row list took 41.5 ms longer, and opening the first message was 6.5 ms quicker. Browser scheduling, server latency, bandwidth and message structure all affect the results.

## Test conditions

The server fixture waits 240 ms for connection setup and 120 ms per round trip. It transfers data at 4 MiB/s. The table uses the case where login returns the server capabilities. The startup script also exercises a separate capabilities request. In that case, first rows took 711.5 and 741 ms, opening an ordinary message took 114.5 and 150.5 ms, the 171 KiB message took 581 and 128 ms, and the message with a PDF took 539.5 and 245.5 ms, respectively.

- Each ordinary message contains about 56 KiB of plain text. The first-open timer starts at the click. The medium message contains 128 KiB of text before Base64 encoding. The test checks the entire decoded text.
- The medium message and PDF cases add 350 ms to folder discovery. The PDF case checks the displayed text and attachment name and fails if the client requests the file.
- The page test waits 1.1 seconds after the first page is complete. It checks both endpoints of the second page, opens its first message, and verifies selection and read state on return.
- The search fixture returns four matches on the current page. A query that matches older rows still needs a full fetch for the results. The test checks that clearing the query restores the original 30 rows.
- The refresh case starts a mailbox check and reopens a recent message 35 ms later. Reopening took 27 ms longer in this run. The switching case adds 800 ms to an unrelated download and then switches back after 50 ms.
- The photo test uses a generated 1536 × 1024 PNG. It verifies the decoded dimensions, aspect ratio and a pixel value. This measures transfer from the local host to Chromium.

## Reproduce

Use the [test prerequisites](BUILD.md) and run from a checkout of 1.16.1 with the previous tag available. Both binaries use the same fixture code.

```bash
set -e
base=$(mktemp -d)
mkdir "$base/old"
git archive v1.16.0 | tar -x -C "$base/old"
cp cmd/mail/{picture,startup}_measure_test.go "$base/old/cmd/mail/"
(cd "$base/old" && go test -c -tags measure -buildvcs=false -o "$base/prev" ./cmd/mail)
go test -c -tags measure -buildvcs=false -o "$base/next" ./cmd/mail
export TRIALS=6
MAIL_FIRST=1 MAIL_SLOW_LIST=1 MAIL_MEDIUM=1 python3 -B tools/startup_test.py "$base/prev" "$base/next"
MAIL_FIRST=1 MAIL_SLOW_LIST=1 MAIL_FILE=1 python3 -B tools/startup_test.py "$base/prev" "$base/next"
MAIL_FIRST=1 TRIALS=18 python3 -B tools/startup_test.py "$base/prev" "$base/next"
MAIL_PAGE_WAIT=1100 python3 -B tools/reader_timing.py "$base/prev" "$base/next"
MAIL_CLEAR=1 python3 -B tools/reader_timing.py "$base/prev" "$base/next"
MAIL_POLL=1 python3 -B tools/reader_timing.py "$base/prev" "$base/next"
python3 -B tools/reader_timing.py "$base/prev" "$base/next"
python3 -B tools/picture_timing.py "$base/prev" "$base/next"
```

The timing harness uses loopback and test credentials. It never opens a personal mailbox or sends a message.
