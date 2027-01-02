package honeypot

import (
	"fmt"
	"path"
	"strings"
)

const fakePasswd = "root:x:0:0:root:/root:/bin/bash\n" +
	"daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin\n" +
	"bin:x:2:2:bin:/bin:/usr/sbin/nologin\n" +
	"www-data:x:33:33:www-data:/var/www:/usr/sbin/nologin\n" +
	"mysql:x:27:27:MySQL Server:/var/lib/mysql:/bin/false\n" +
	"deploy:x:1000:1000::/home/deploy:/bin/bash\n"

const fakePS = "USER       PID %CPU %MEM    VSZ   RSS TTY      STAT START   TIME COMMAND\n" +
	"root         1  0.0  0.3 168392 11880 ?        Ss   09:12   0:04 /sbin/init\n" +
	"root      1365  0.0  0.2  98244  4320 ?        Ss   09:12   0:00 /usr/sbin/sshd -D\n" +
	"root      2025  3.1 12.4 2841532 182940 ?      Sl   09:13   2:41 java -Xmx1024M -jar app-api.jar\n" +
	"mysql     2410  1.2  9.8 1249812 145220 ?      Sl   09:13   1:02 /usr/sbin/mysqld\n" +
	"www-data  3011  0.0  0.4 452120  6208 ?        S    09:14   0:00 nginx: worker process\n"

func fakeCommand(raw string, cwd *string, history []string) (string, bool) {
	c := strings.TrimSpace(raw)
	if c == "" {
		return "", false
	}
	low := strings.ToLower(c)
	fields := strings.Fields(c)
	name := fields[0]

	switch {
	case low == "exit" || low == "logout" || low == "quit":
		return "logout\n", true
	case low == "pwd":
		return *cwd + "\n", false
	case name == "cd":
		arg := "/root"
		if len(fields) > 1 && fields[1] != "~" {
			arg = fields[1]
		}
		if arg == "~" {
			arg = "/root"
		} else if !strings.HasPrefix(arg, "/") {
			arg = path.Join(*cwd, arg)
		} else {
			arg = path.Clean(arg)
		}
		*cwd = arg
		return "", false
	case low == "whoami":
		return "root\n", false
	case strings.HasPrefix(low, "id"):
		return "uid=0(root) gid=0(root) groups=0(root)\n", false
	case low == "hostname":
		return "web-prod-01\n", false
	case strings.HasPrefix(low, "uname"):
		return "Linux web-prod-01 5.15.0-91-generic #101-Ubuntu SMP Tue Nov 14 13:30:08 UTC 2023 x86_64 x86_64 x86_64 GNU/Linux\n", false
	case name == "ls" || name == "ll" || name == "dir":
		if strings.Contains(c, "-a") || strings.Contains(c, " -la") {
			return "total 44\ndrwx------ 5 root root 4096 Jan  1 09:14 .\ndrwxr-xr-x 3 root root 4096 Jan  1 09:12 ..\n" +
				"-rw------- 1 root root  812 Jan  1 09:13 .bash_history\n-rw-r--r-- 1 root root 3106 Jan  1 09:12 .bashrc\n" +
				"drwx------ 2 root root 4096 Jan  1 09:12 .ssh\n-rw-r--r-- 1 root root 1720 Jan  1 09:10 backup.tar.gz\n" +
				"drwxr-xr-x 3 root root 4096 Jan  1 09:12 wwwlogs\n", false
		}
		return "backup.tar.gz  wwwlogs\n", false
	case name == "cat":
		target := ""
		if len(fields) > 1 {
			target = fields[len(fields)-1]
		}
		switch target {
		case "/etc/passwd":
			return fakePasswd, false
		case "/etc/shadow":
			return "cat: /etc/shadow: Permission denied\n", false
		case "/proc/cpuinfo":
			return "processor\t: 0\nvendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Xeon(R) Gold 6338 CPU @ 2.00GHz\ncpu cores\t: 4\n\n", false
		case ".bash_history", "/root/.bash_history":
			return "cd /var/www\nls -la\ncat .env\nsystemctl status nginx\n./deploy.sh\n", false
		case ".env", "/var/www/.env":
			return "APP_ENV=production\nDB_HOST=127.0.0.1\nDB_DATABASE=app_prod\nDB_USERNAME=appuser\nDB_PASSWORD=decoy_only_not_real\n", false
		}
		return fmt.Sprintf("cat: %s: No such file or directory\n", target), false
	case name == "ps":
		return fakePS, false
	case strings.HasPrefix(low, "free"):
		return "              total        used        free      shared  buff/cache   available\nMem:        3880236     2201184      231044       12456     1448008     1370476\nSwap:             0           0           0\n", false
	case strings.HasPrefix(low, "df"):
		return "Filesystem     1K-blocks     Used Available Use% Mounted on\n/dev/vda1       41247488 36194208   2979120  93% /\ntmpfs            1940116        0   1940116   0% /dev/shm\n", false
	case name == "netstat" || name == "ss":
		return "tcp        0      0 0.0.0.0:22              0.0.0.0:*               LISTEN\ntcp        0      0 127.0.0.1:3306          0.0.0.0:*               LISTEN\ntcp        0      0 0.0.0.0:80              0.0.0.0:*               LISTEN\ntcp        0      0 0.0.0.0:443             0.0.0.0:*               LISTEN\n", false
	case name == "ifconfig" || low == "ip a" || low == "ip addr":
		return "eth0: flags=4163<UP,BROADCAST,RUNNING,MULTICAST>  mtu 1500\n        inet 10.0.0.12  netmask 255.255.255.0  broadcast 10.0.0.255\n        inet6 fe80::216:3eff:fe0a:b0c  prefixlen 64  scopeid 0x20<link>\n", false
	case name == "curl" || name == "wget":
		url := ""
		for _, f := range fields[1:] {
			if strings.HasPrefix(f, "http://") || strings.HasPrefix(f, "https://") || strings.HasPrefix(f, "ftp://") {
				url = f
				break
			}
		}
		if url == "" {
			url = "http://example.com/payload"
		}
		if name == "wget" {
			file := path.Base(url)
			if file == "." || file == "/" || file == "" {
				file = "index.html"
			}
			return "--2027-01-02 09:14:22--  " + url + "\nHTTP request sent, awaiting response... 200 OK\nSaving to: '" + file + "'\n\n'" + file + "' saved [1832/1832]\n", false
		}
		return "", false
	case name == "echo":
		return strings.Join(fields[1:], " ") + "\n", false
	case name == "history":
		var b strings.Builder
		for i, h := range history {
			fmt.Fprintf(&b, "%5d  %s\n", i+1, h)
		}
		return b.String(), false
	case name == "env":
		return "SHELL=/bin/bash\nUSER=root\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\nHOME=/root\n", false
	case name == "chmod" || name == "chown" || name == "mkdir" || name == "touch" || name == "rm" || name == "cp" || name == "mv":
		return "", false
	case name == "systemctl" || name == "service":
		if strings.Contains(c, "status") {
			return "● nginx.service - A high performance web server\n   Active: active (running) since Fri 2027-01-01 09:12:00 CST; 2h ago\n", false
		}
		return "", false
	default:
		return fmt.Sprintf("-bash: %s: command not found\n", name), false
	}
}
