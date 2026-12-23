# spareseed

**English** | [简体中文](README.zh-CN.md)

Turn spare disk space into seeders for torrents that are close to losing their last copy.

You tell it "I can spare 200 GB". It picks the torrents that most need a seeder and fit in that space, hands them to qBittorrent, and keeps seeding. It then looks after itself in the background: it follows the list when that changes, swaps out torrents that go nowhere and fills any room that frees up. You set it up once.

## Start in three steps

**1. Install qBittorrent.** Download it from <https://www.qbittorrent.org/>. You need version 5.0 or newer. Open it once and accept the notice.

**2. Download spareseed.** Open [Releases](https://github.com/cyriusweng/spareseed/releases/latest), download the package for your system and unzip it.

| System | Package | After unzipping |
|---|---|---|
| Windows | `windows-amd64` (ordinary PCs) or `windows-arm64` | `spareseed.exe` |
| macOS | `macos-arm64` (Apple silicon) or `macos-amd64` (Intel) | `Spareseed.app` |
| Linux | `linux-amd64` or `linux-arm64` | `spareseed` |

**3. Double-click it.** A page opens in your browser. The first time, follow the page:

1. If the page says it cannot reach qBittorrent: close qBittorrent completely, click "打开控制接口", open qBittorrent again and click "重新检查".
2. Enter how many GB you can spare and confirm the folder for the files. The page shows how much room that disk has left.
3. Click "看看它会挑哪些" to see the list, then "确认开始".

That is all. It runs in the background and starts again after a reboot. To see progress or change the number, double-click it once more.

<details>
<summary>What Windows and macOS say the first time</summary>

Windows may show "Windows protected your PC", because the program has no digital signature. Click "More info" and then "Run anyway".

macOS may say it cannot open the app because the developer cannot be verified. Right-click `Spareseed.app` and choose "Open". Or go to System Settings, Privacy & Security, and click "Open Anyway".

The Linux package holds a plain program file. In a terminal, go to that folder, run `chmod +x spareseed`, then `./spareseed`. Starting at login needs a systemd user session.

</details>

## What it does on your computer

- **It never goes over the number you gave.** Every torrent it adds is written in a ledger, and the next round subtracts what is already used. The files go to the folder you chose, in a qBittorrent category called `spareseed`.
- **It follows the list, which changes every 2 hours.** Every two hours it checks the list and fills any room with new torrents.
- **It swaps out torrents that go nowhere.** One that still has no file information after a day is removed. One that moved almost nothing in three days, with no seeder, is deleted and its room goes to others.
- **It looks every 5 minutes.** Those checks talk only to qBittorrent on this machine.
- **The first time you click "打开控制接口"**, it writes five lines into the qBittorrent settings file: turn the control interface on, let only this machine connect (address `127.0.0.1`), and set a random password. The earlier file is kept next to it with `.spareseed-backup` added to its name. The password stays in your own cache folder.
- **Only this computer can open the page.** Its address carries a token that only your copy of the program knows.

Its own records (the ledger, settings and log) live in the cache folder: `%LOCALAPPDATA%\spareseed\cache` on Windows, `~/Library/Caches/spareseed` on macOS, `~/.cache/spareseed` on Linux.

## Dead torrents: what they are and whether to help

The list contains torrents that have no seeder left. The page asks whether you want to help with them.

If you say yes, it holds up to 100 of them. Each starts as a tiny link and takes no space. In testing, many of them later found partial copies online and began to take disk space, so they have their own allowance: by default a fifth of your budget and at least 5 GB. You can change it under "更多选项". When they pass the allowance, the largest ones are stopped until there is room. Each one that completes is logged as "救回来一个死种": one more copy saved.

Saying "先不用" changes nothing else.

## Stopping

- **Pause the keeper:** click "暂停自动运行" on the page. Torrents keep downloading and seeding. It only stops swapping and filling.
- **Quit for good:** click "彻底退出" on the page. It shuts itself down and no longer starts at boot.
- **Delete the files too:** in qBittorrent, delete the torrents in the `spareseed` category and tick "Also delete the files". Then delete the spareseed program and the cache folder.
- **Turn the control interface off:** in qBittorrent, open Tools, Options, Web UI, and untick "Web User Interface (Remote control)".

## Questions people ask

**Downloads are slow. Is that normal?**
Yes. Many torrents have one or two seeders left, uploading from home connections. Some run at a few MB/s, some at tens of KB/s.

**How long does it take?**
It depends on the size of the torrent and on the other side. Small ones of a few GB usually finish within hours. Large ones of tens of GB can take days. Seeding starts by itself when a download completes.

**Can I switch the computer off?**
Yes. Progress is kept and it carries on after the next boot. While the computer is off, nobody can fetch your copy. Tick "Start qBittorrent on system start" in qBittorrent (Tools, Options, General) so that both programs come up by themselves.

**Will it fill my disk?**
It never goes over the number you gave. Before it starts, it also checks how much room the disk has left and tells you when that is too little.

**Where is it after a reboot?**
Windows: a file called `spareseed.cmd` in your Startup folder. macOS: `~/Library/LaunchAgents/github.cyriusweng.spareseed.plist`. Linux: a user unit called `spareseed.service`. "彻底退出" on the page removes them. To run without starting at boot, untick the box above "更多选项" and save.

**Can I limit the upload speed?**
Yes, in qBittorrent: Tools, Options, Speed. spareseed leaves those alone.

**Does it work with another BitTorrent client?**
It supports qBittorrent only.

**Does it send any of my data anywhere?**
No. It talks to two places only: the public list on GitHub, and qBittorrent on this machine. No other computer can open the page.

**What is the risk?**
Seeding means sending these files from your computer to other people. The list holds books, papers and magazines, and much of that is under copyright. That legal risk sits with the person who seeds. Your IP address is visible to the peers that connect and to trackers, so use a VPN if that matters to you.

**Something went wrong. What now?**
Open an [issue](https://github.com/cyriusweng/spareseed/issues) with your system, your qBittorrent version and the last lines under "最近做了什么" on the page.

## How it chooses

It takes torrents with 1 to 5 seeders. It skips a lone seeder facing a crowd of leechers, because nobody is usually uploading then. Torrents are grouped by seeder count and size band and shuffled inside each group, so every volunteer gets a different list. By default a quarter of the budget goes to large torrents and the rest to small ones. Under "更多选项" you can switch to "数量优先" (as many torrents as possible) or "大种子优先" (largest first).

## Command line

Double-clicking is enough for most people. The commands are:

```
spareseed                  open the page
spareseed doctor           check that qBittorrent can be reached
spareseed setup            turn on the control interface while qBittorrent is closed
spareseed plan --gb 200    show what it would pick, without adding anything
spareseed status           list the current torrents
spareseed --background     run in the background without opening the page
```

## Where the data comes from

The default list comes from the ATor project, <https://github.com/Project-ELYX/ATor>. It is in the public domain and refreshes every 2 hours with the seeder and leecher count of each torrent at that moment. To use another list, put its address in `source_url` inside `settings.json` in the cache folder. Its columns must match the default list.

## How far it has been tested

It has run for real on Linux with qBittorrent 5.3.1: starting, filling in the background, swapping, the dead-torrent allowance, pausing and quitting. The Windows and macOS packages come from the same code and are built automatically, and they have not run on a real machine yet. If one fails to start, please open an issue.

## Build it yourself

You need Go 1.22 or newer. It uses the standard library only.

```
go build -o spareseed .
go test ./...
```

## Licence

MIT, see [LICENSE](LICENSE).
