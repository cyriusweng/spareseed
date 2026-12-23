# spareseed

把闲置的硬盘空间拿出来，给快没人保存的种子做种。

你告诉它「我能出 200 GB」，它从一份公开清单里挑出最缺做种者、又正好放得下的种子，交给 qBittorrent 下载，之后一直做种。挑哪些、怎么设置、空间怎么分，都由它完成。

## 先认识几个词

种子是一份文件的「目录加校验码」，本身很小，真正的内容要靠它去找。手里有完整一份的人叫「做种者」，还在下载的人叫「下载者」。做种就是把自己那份完整文件开着，让别人来拿。一份文件的做种者越少，越容易在某一天彻底消失，所以最缺做种者的那份最需要有人伸手。

qBittorrent 是一个免费的下载软件，Windows、macOS 和 Linux 都能用，负责真正的下载和上传。tracker 是一些小服务器，帮你找到其他做种者和下载者在哪里。

## 用之前准备好

一台可以长时间开着的电脑，一块有闲置空间的硬盘（外接硬盘也行），能上网。再去 qBittorrent 官网 <https://www.qbittorrent.org/> 下载安装。装好先打开一次，它会弹出一份使用须知，读完点同意。

现在这一版要在终端里敲命令，所以还需要 Python：Windows 和 macOS 去 <https://www.python.org/downloads/> 安装，Windows 安装时勾上「Add python.exe to PATH」；Linux 一般自带。不用敲命令的安装包还在做。

## 第一次使用

1. 下载本仓库：点页面上的绿色「Code」按钮，选「Download ZIP」，解压后得到一个 spareseed 文件夹。
2. 打开终端，进入这个文件夹。Windows 在文件夹里右键，选「在终端中打开」；macOS 打开「终端」，输入 `cd `（cd 后面有个空格），把文件夹拖进去，回车；Linux 用你平时的终端。
3. 把 qBittorrent 完全关掉，然后运行下面的命令。它会替你打开 qBittorrent 的远程开关。Windows 写 `python`，macOS 和 Linux 写 `python3`，下同。

   ```
   python spareseed.py setup
   ```

4. 打开 qBittorrent，再运行检查命令。五行开头都是 ok，说明连通了。

   ```
   python spareseed.py doctor
   ```

5. 填上你能出多少空间、文件放在哪个文件夹。数字不要超过这块硬盘剩下的空间，放文件的文件夹要先建好。数字和路径换成你自己的，Windows 的路径写成 `"D:\spareseed"` 这样带引号的样子。

   ```
   python spareseed.py apply --gb 200 --dir "D:\spareseed"
   ```

   屏幕上会列出它挑中的种子。想先看清单、暂时不加，在命令末尾加上 `--dry-run`。

6. 随时运行 `python spareseed.py status` 看进度。也可以直接在 qBittorrent 窗口里看，左边有一个叫 spareseed 的分类。

## 它在你电脑上做了什么

`setup` 往 qBittorrent 的设置文件里写了五行，原文件备份成同目录下的 `qBittorrent.conf.spareseed-backup`（Windows 和 macOS 是 `.ini.spareseed-backup`）。这五行只做两件事：打开 qBittorrent 的控制接口，并且只让本机连它（地址 `127.0.0.1` 的意思是「只有这台电脑」）；给这个接口设一个随机密码，密码存在你自己的缓存目录里（Windows 是 `%LOCALAPPDATA%\spareseed`，macOS 是 `~/Library/Caches/spareseed`，Linux 是 `~/.cache/spareseed`）。

`apply` 把挑中的种子加进 spareseed 分类，文件放进你指定的文件夹，并且记一本账：加过多少空间，下次运行先扣掉，不会超过你填的数字。

`doctor` 检查三件对长期做种要紧的事：不预先占满硬盘空间、不设分享率和做种时间的上限、开着 DHT（一种不用 tracker 也能找到人的办法）。qBittorrent 装好默认就是这样，一般不用改。

## 想停下来

暂停：在 qBittorrent 里全选 spareseed 分类，点暂停。彻底不要了：删掉这些种子，勾上「同时删除文件」。关掉控制接口：qBittorrent 的「工具 → 选项 → Web UI」里取消勾选「Web 用户界面（远程控制）」。卸载本工具：删掉 spareseed 文件夹和上面说的缓存目录。

## 常见问题

- 速度很慢，正常吗？正常。很多种子只剩一两个做种者，他们用家里的宽带上传。实测快的有 4 MB/s，慢的只有几十 KB/s。
- 要等多久？看种子多大、对面传得多快。几 GB 的小种子通常几小时内下完，几十 GB 的大种子可能要几天甚至更久。下载完它就自动开始做种，不用再管。
- 电脑能关机吗？能。进度会保留，下次开机打开 qBittorrent 就接着来。只是关机的时候，别人拿不到你这一份。
- 会把硬盘占满吗？不会超过你填的数字。填之前它还会看一眼硬盘剩多少，剩得不够就直接告诉你。
- 空间用完了，想换别的种子？现在要手动：在 qBittorrent 里删掉不要的，再运行一次 `apply`。自动替换还在做。
- 有风险吗？做种等于把你电脑里的这些文件发给别人。清单里是书籍、论文和杂志的存档，其中很多受版权保护，这部分法律风险由做种的人自己承担。你的 IP 地址对连上来的同伴和 tracker 可见，在意的话用 VPN。

## 数据从哪来

默认清单来自 ATor 项目 <https://github.com/Project-ELYX/ATor>。它是公有领域的公开数据，每 2 小时更新一次，记录每个种子当时有几个做种者和下载者。

挑法是这样的：只挑还有 1 到 5 个做种者的；一个做种者面对一大群下载者的先跳过，那种情况多半没人真正在上传；按「做种数 × 大小档」分组，组内随机排，这样每个人拿到的清单都不一样。默认把四分之一的预算给大种子，其余给小种子；加 `--mode small` 或 `--mode big` 可以改。想换一份清单，加 `--source-url`，只要列名和上面那份一样。

## 给开发者

Python 3.8 以上，只用标准库。`spareseed.py` 是命令行入口，`swarm.py` 负责下载清单和挑选，`qbt.py` 负责和 qBittorrent 通信以及写它的设置。跑测试用 `python -m unittest -v`，代码检查用 `ruff check .`。

控制 qBittorrent 走它的 WebUI API，文档在 <https://github.com/qbittorrent/qBittorrent/wiki/WebUI-API-(qBittorrent-5.0)>。Arch Linux 把桌面版和无界面版拆成了 `qbittorrent` 和 `qbittorrent-nox` 两个包，两个都带 WebUI。

## 许可

MIT，见 [LICENSE](LICENSE)。
