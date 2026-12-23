package main

// spareseed, the command line. Without arguments it opens the page.

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
)

const usageText = `spareseed 把闲置的硬盘空间拿来，给快没人保存的种子做种。

不带参数     打开管理页面（已经在运行的话，直接打开它的页面）
--background 在后台运行，不开页面（开机自启用的是这个）

其他命令：
  doctor                检查能不能连上 qBittorrent，以及几项设置
  setup                 qBittorrent 关着时，替它打开控制接口
  plan    --gb 200      看看它会挑哪些种子，不加进去
  apply   --gb 200 --dir 文件夹   挑好并加进 qBittorrent（只做这一次）
  start   --gb 200 --dir 文件夹   开始：加种子，并在后台一直照看
  stop                  暂停后台照看
  status                看现在的种子

通用选项：--url（qBittorrent 控制接口地址，默认 http://127.0.0.1:7474）
          --mode（balanced 均衡 / small 数量优先 / big 大种子优先，默认 balanced）
          --source-url（清单地址，默认用公开的 ATor 清单）
          --trackers-url（一份纯文本 tracker 列表，加到每个新种子里）`

func main() {
	args := os.Args[1:]
	background := slices.Contains(args, "--background")
	args = slices.DeleteFunc(args, func(a string) bool { return a == "--background" })
	if len(args) == 0 {
		if err := runUI(!background); err != nil {
			fatal(err)
		}
		return
	}
	if err := command(args); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "错误：", err)
	alert(err.Error())
	os.Exit(1)
}

type options struct {
	url, source, trackers, dir, mode, profile string
	gb                                        float64
	port, seed                                int
	dryRun, refresh, json, noAutostart        bool
}

func command(args []string) error {
	name, rest := args[0], args[1:]
	if name == "help" || name == "--help" || name == "-h" {
		fmt.Println(usageText)
		return nil
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, "用法：spareseed %s [选项]\n%s\n", name, usageText) }
	o := &options{mode: "balanced", url: defaultURL}
	switch name {
	case "doctor", "status", "setup", "stop":
		fs.StringVar(&o.url, "url", defaultURL, "qBittorrent 控制接口地址")
	case "plan", "apply", "start":
		fs.Float64Var(&o.gb, "gb", 0, "你能出多少空间（GB）")
		fs.StringVar(&o.dir, "dir", "", "放文件的文件夹")
		fs.StringVar(&o.mode, "mode", "balanced", "挑选方式")
		fs.StringVar(&o.source, "source-url", "", "清单地址")
		fs.StringVar(&o.trackers, "trackers-url", "", "tracker 列表地址")
	}
	switch name {
	case "plan":
		fs.BoolVar(&o.refresh, "refresh", false, "重新下载清单")
		fs.BoolVar(&o.json, "json", false, "按 JSON 输出")
		fs.IntVar(&o.seed, "seed", 0, "随机种子，默认用本机固定的那个")
	case "apply":
		fs.BoolVar(&o.dryRun, "dry-run", false, "只看计划，不加")
	case "setup":
		fs.StringVar(&o.profile, "profile", "", "qBittorrent 用 --profile 指定的文件夹")
		fs.IntVar(&o.port, "port", defaultPort, "控制接口端口")
	case "start":
		fs.BoolVar(&o.noAutostart, "no-autostart", false, "不设置开机自启")
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if !slices.Contains(modes, o.mode) {
		return fmt.Errorf("--mode 只能是 %v", modes)
	}
	c := newClient(o.url)
	var err error
	switch name {
	case "doctor":
		err = cmdDoctor(c)
	case "status":
		err = cmdStatus(c)
	case "setup":
		var r setupResult
		if r, err = setupWebUI(o.profile, o.port); err == nil {
			fmt.Printf("设置已写入 %s\n", r.SettingsPath)
			fmt.Printf("控制接口只在本机 127.0.0.1:%d 上打开，本机用它不需要登录\n", r.Port)
			if r.NewPassword {
				fmt.Printf("生成了一个随机密码，存在 %s\n", r.PasswordPath)
			} else {
				fmt.Println("原来设过的控制接口密码保持不变")
			}
			fmt.Println("接下来：打开 qBittorrent，如果有使用须知就点同意，然后运行 spareseed doctor")
		}
	case "plan":
		err = cmdPlan(c, o)
	case "apply":
		err = cmdApply(c, o, false)
	case "start":
		err = cmdStart(c, o)
	case "stop":
		var cur settings
		if cur, err = loadSettings(); err == nil {
			cur.Enabled = false
			err = saveSettings(cur)
			if err == nil {
				fmt.Println("暂停了后台照看。已经在下载或做种的种子不受影响。")
			}
		}
	default:
		err = fmt.Errorf("不认识的命令 %q。运行 spareseed help 看用法", name)
	}
	return err
}

func cmdDoctor(c *client) error {
	version, checks, err := doctor(c)
	if err != nil {
		fmt.Println("失败  连不上 qBittorrent 的控制接口。先把 qBittorrent 完全关掉，运行 spareseed setup，再打开它")
		return err
	}
	fmt.Printf("ok    qBittorrent %s 已连上\n", version)
	for _, ch := range checks {
		if ch.OK {
			fmt.Println("ok   ", ch.Label)
		} else {
			fmt.Println("注意 ", ch.Label)
		}
	}
	return nil
}

func cmdStatus(c *client) error {
	view, err := status(c, category)
	if err != nil {
		return err
	}
	if len(view.Torrents) == 0 {
		fmt.Println("还没有种子。先运行 spareseed start")
		return nil
	}
	fmt.Printf("%d 个种子，共 %.2f GB，%d 个没动静\n", len(view.Torrents), view.TotalGB, view.Stalled)
	for _, t := range view.Torrents {
		fmt.Printf("%6.1f%%  %-12s %8.2f GB  做种者 %2d  下载者 %3d  %7.0f KB/s  %s\n",
			t.Progress*100, t.State, float64(t.Size)/gib, t.NumSeeds, t.NumLeechs, float64(t.Dlspeed)/1024, t.Name)
	}
	return nil
}

func currentSettings(o *options) (settings, error) {
	s, err := loadSettings()
	if err != nil {
		return s, err
	}
	s.GB, s.Mode = o.gb, o.mode
	s.WebUIURL = strings.TrimRight(o.url, "/")
	if o.source != "" {
		s.SourceURL = o.source
	}
	if o.trackers != "" {
		s.TrackersURL = o.trackers
	}
	if s.GB <= 0 {
		return s, fmt.Errorf("请用 --gb 填上你能出多少空间")
	}
	return s, nil
}

func cmdPlan(c *client, o *options) error {
	s, err := currentSettings(o)
	if err != nil {
		return err
	}
	p, err := makePlan(c, sourceURL(s), s, int64(o.seed))
	if err != nil {
		return err
	}
	if o.json {
		return json.NewEncoder(os.Stdout).Encode(p)
	}
	fmt.Printf("已经用了 %.2f GB，还能放 %.2f GB\n", p.SpentGB, p.RemainingGB)
	fmt.Printf("%d 个种子，共 %.2f GB\n", len(p.Torrents), p.UsedGB)
	for _, t := range p.Torrents {
		fmt.Printf("%9.2f GB  做种者 %d  下载者 %3d  %s\n", t.SizeGB, t.Seeders, t.Leechers, t.Name)
	}
	return nil
}

func cmdApply(c *client, o *options, background bool) error {
	s, err := currentSettings(o)
	if err != nil {
		return err
	}
	if s.Dir, err = prepareFolder(o.dir); err != nil {
		return err
	}
	if err := checkBudget(s.Dir, s.GB); err != nil {
		return err
	}
	p, err := makePlan(c, sourceURL(s), s, int64(o.seed))
	if err != nil {
		return err
	}
	if len(p.Torrents) > 0 {
		fmt.Printf("准备加入 %d 个种子，共 %.2f GB\n", len(p.Torrents), p.UsedGB)
	}
	if o.dryRun {
		return nil
	}
	if err := applyPlan(c, p, s); err != nil {
		return err
	}
	if !background {
		fmt.Printf("已加入 %d 个种子，qBittorrent 正在取它们的信息\n", len(p.Torrents))
	}
	return nil
}

func cmdStart(c *client, o *options) error {
	s, err := currentSettings(o)
	if err != nil {
		return err
	}
	o.dryRun = false
	if err := cmdApply(c, o, true); err != nil {
		return err
	}
	s, err = currentSettings(o)
	if err != nil {
		return err
	}
	s.Dir, _ = prepareFolder(o.dir)
	s.Enabled = true
	if !o.noAutostart {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if err := enableAutostart(exe); err != nil {
			return err
		}
		s.AutoStart = true
	}
	if err := saveSettings(s); err != nil {
		return err
	}
	if s.AutoStart {
		fmt.Println("开始了。关掉这个窗口也不影响：下次开机会自动在后台运行。")
	} else {
		fmt.Println("开始了。这次只在后台照看，下次开机不会自己启动。")
	}
	fmt.Println("想改或想停：直接运行 spareseed 打开页面。")
	return nil
}
