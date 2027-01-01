# Reading performance

[MAIL](../README.md) starts a new iCloud connection when you open an Edge favorite. It does not keep an on-disk mailbox cache. A cold start still includes connection setup, authentication, mailbox selection and the first message list.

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
