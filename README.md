# MAIL

**Sign in once. Open your iCloud inbox from an Edge favorite, even after a Windows restart.**

**[Download MAIL.exe for Intel or AMD](https://github.com/Gagnofish/MAIL/releases/download/v1.16.6/MAIL.exe)** · [Windows on Arm](https://github.com/Gagnofish/MAIL/releases/download/v1.16.6/MAIL-arm64.exe) · [Release notes](https://github.com/Gagnofish/MAIL/releases/tag/v1.16.6) · [SHA-256 checksums](https://github.com/Gagnofish/MAIL/releases/download/v1.16.6/SHA256SUMS.txt)

## Why use MAIL when iCloud.com already has Mail?

When your web session expires, iCloud.com can ask you to sign in again. MAIL connects directly to iCloud Mail using an Apple app-specific password saved in Windows Credential Manager. **You can sign out of iCloud.com and still open your inbox with one click.**

Edge starts MAIL when you open the favorite. There’s no app to launch first, no startup service and no mailbox cache on disk. Your sign-in works as long as the saved password stays valid and available to your Windows account. You’ll need to reconnect if you sign out of MAIL, delete the saved credential, or lose access because Apple revokes the password.

Windows 10 and 11 · Microsoft Edge · English and Simplified Chinese · Light and dark themes that follow Windows

![MAIL showing mailboxes, the inbox, and an illustrated newsletter in the reading pane](docs/screenshots/inbox.png)

[Dark mode](docs/screenshots/inbox-dark.png) · [Search](docs/screenshots/search.png) · [Message actions](docs/screenshots/menu.png) · [Multiple selection](docs/screenshots/batch.png) · [Reply with an attachment](docs/screenshots/reply.png) · [Download progress](docs/screenshots/download.png)

*The screenshots use a fictional account and sample messages.*

## Get started

Download **one EXE** for your PC. Most PCs use `MAIL.exe`. Use `MAIL-arm64.exe` on Windows on Arm. The downloads are unsigned. Get them from [this repository’s releases](https://github.com/Gagnofish/MAIL/releases) and verify the checksum before running them.

1. **Run the download once.** Setup installs MAIL for your Windows user, copies the extension folder path to your clipboard, replacing its contents, and opens `edge://extensions`.
2. **Enable Developer mode** and click **Load unpacked**. Press **Ctrl+V** in the **Folder** box and click **Select Folder**. If you need the path, use `%LOCALAPPDATA%\MAIL-iCloud\extension`.
3. **Save the MAIL extension page as a favorite** with **Ctrl+D** before signing in. The permanent address is `chrome-extension://agcnhjkkojeofegngaamdoppigaopkae/index.html`. A temporary address beginning with `127.0.0.1` only works in the current session.
4. **Sign in** with your iCloud Mail address and an Apple app-specific password. To generate one, enable two-factor authentication and open **Sign-In and Security → App-Specific Passwords** at [account.apple.com](https://account.apple.com/). Never enter your main Apple Account password in MAIL.

[View the sign-in screen](docs/screenshots/signin.png)

From now on, click the favorite to open MAIL, even after a restart. Edge starts the local program on demand. You can delete the downloaded EXE. Keep the installed `%LOCALAPPDATA%\MAIL-iCloud` folder, extension and Developer mode enabled. Edge may remind you about extensions from other sources.

**Language** · Choose the language button on the sign-in page or in the inbox to switch between English and Simplified Chinese. The same download includes both. The choice applies to the interface and leaves message content intact. Switching languages reloads the tab, so the language button is available again when downloads finish.

## Work with mail

| Task | How it works |
| --- | --- |
| Read | Open a message to mark it as read. Previewing the list or hovering over a row leaves it unread. Use **Show Plain Text** below a rich message to change views. |
| Search | Enter a term and press **Enter**. Combine up to four terms, select a field or a date range, or filter by read status and flag. Search runs in the current mailbox. |
| Organize | Drag a message to a mailbox. Use **More** for additional actions, including Archive and Junk. Select several messages with **Ctrl** or **Shift**, or select the current page of up to 30 messages. |
| Delete | Delete moves mail to Trash. Move it back to the inbox to restore it. Permanent deletion and emptying Trash require confirmation. Changes sync to iCloud. |
| Write | Compose, reply or forward. Add formatting, drag files into the composer or paste a screenshot. Save a draft before closing the tab. MAIL does not autosave drafts. |
| Download | Click an attachment, including a named inline photo or document. Use **More** to download a complete message as an `.eml` file when available. |

**Find a download.** Keep the MAIL tab open while the file transfers. You can read other messages and follow progress at the bottom of the inbox. If a transfer fails, choose **Retry**. Once MAIL hands a file to Edge, press **Ctrl+J** and choose **Show in folder** to find it. If Edge blocked the save or you dismissed the prompt, choose **Save Again** or click the same attachment again. Either action reuses the completed file for up to two minutes while its download entry is open.

**Slow attachments.** MAIL pauses background message previews while you download. For a slow, large attachment, the local reader can split the file across up to three read-only connections. Faster connections take larger chunks. MAIL keeps extra connections only when they help. A shared network limit still applies. [See the download tests](docs/PERFORMANCE.md).

The plain-text view shows up to 384 KiB. If a message is cut short, use **More** to download the original when available. The editor accepts up to 500,000 bytes of UTF-8 text.

Available actions depend on the mailbox and server permissions. For an Archive button in the toolbar, open **Mailbox Settings → Show Archive in Toolbar**. Use iCloud.com for server rules, forwarding settings and alias management.

[Apple’s 20 MB message limit](https://support.apple.com/en-us/102198) includes headers, message text and encoded attachments. A short message typically fits about 14 MB of files. MAIL checks the encoded size before sending. Mail Drop is unavailable through this client.

## Privacy and translation

- **Credentials.** The extension asks only for native messaging access. The local program connects directly to Apple over encrypted IMAP and SMTP connections. Windows Credential Manager stores the app-specific password for the current Windows user. Closing a tab keeps the sign-in. Signing out removes the saved credential. A revoked password requires a new sign-in.
- **Local data.** MAIL keeps previews, recently opened messages, searches and images in session memory. It has no on-disk mailbox cache. It saves installation files, language and update preferences, and may save a timestamp for the preferred IMAP login format. Files you explicitly download go to your browser’s download location.
- **Remote images.** Opening a message automatically loads public HTTPS images and backgrounds. Senders may learn your IP address and when you opened the message. MAIL does not provide Apple’s Mail Privacy Protection relay. Email scripts and forms are blocked. Complex layouts, unavailable images and very large messages can differ from Apple Mail.
- **Translation.** The favorite normally opens a temporary local reading page in the same tab. A translation extension with access to that page can read messages and may send them to its provider. Grant access only to extensions you trust. If a message does not translate, try **Show Plain Text**. If the local page is unavailable, MAIL silently uses the extension reader. To always use that reader, append `#private` to the permanent address.

## Updates

Choose **Updates → Check for Updates → Update Now**. Once installation finishes, close all MAIL tabs and reopen the original favorite. The extension and the Windows program update together. Keep your existing sign-in.

[Update dialog](docs/screenshots/updates.png) · [Dark mode](docs/screenshots/updates-dark.png)

The installed version checks GitHub Releases daily while MAIL is in use unless you turn off automatic updates. GitHub receives normal download requests. MAIL sends no email or credentials with them. The updater verifies the release source, SHA-256 digest, architecture and extension identity. Checksums rely on the security of this repository and its release workflow.

If GitHub limits requests, wait until the displayed retry time or close all MAIL tabs and run the latest EXE. For version 1.5, use the EXE and click **Reload** for MAIL in `edge://extensions` once. The ZIP files are for the updater and source review.

## Remove MAIL

Sign out first to remove the saved password. Close all MAIL tabs and remove the extension and favorite from Edge. Press **Win+R**, run `"%LOCALAPPDATA%\MAIL-iCloud\MAIL.exe" --remove-edge`, then delete the `%LOCALAPPDATA%\MAIL-iCloud` folder. You can also revoke the app-specific password in your Apple Account.

## Development

[Build and test](docs/BUILD.md) · [Performance measurements](docs/PERFORMANCE.md) · [Third-party notices](cmd/mail/NOTICES.txt)

MAIL is an independent project. Apple and Microsoft do not sponsor or endorse it.
