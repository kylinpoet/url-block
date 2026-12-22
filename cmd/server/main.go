// 命令 server 是教师服务端入口：加载规则并启动 Web 管理页与规则下发 API。
package main

import (
	"flag"
	"log"
	"path/filepath"

	"url-block/internal/rules"
	"url-block/internal/server"
	"url-block/internal/version"
)

func main() {
	addr := flag.String("addr", ":8777", "监听地址，如 :8777")
	dir := flag.String("dir", ".", "rules.json 与 students.json 存放目录")
	pass := flag.String("pass", "", "设置或重置管理密码（忘记密码时用），留空则保持现有密码")
	wol := flag.String("wol", "255.255.255.255", "远程开机魔术包的广播地址（部分网络需改为网段广播，如 10.230.39.255）")
	client := flag.String("client", "", "待分发的客户端安装包路径（默认取服务端同目录的 urlblock-client.exe）")
	flag.Parse()

	log.Printf("[服务端] 版本 %s", version.Version)

	store, err := rules.NewStore(filepath.Join(*dir, "rules.json"))
	if err != nil {
		log.Fatalf("[服务端] 加载规则失败: %v", err)
	}
	log.Printf("[服务端] 已加载规则版本 v%d", store.Version())

	s := server.New(store, *addr)
	s.SetWOLBroadcast(*wol)
	s.Students().SetFile(filepath.Join(*dir, "students.json"))
	s.Auth().SetFile(filepath.Join(*dir, "admin.json"))
	s.Exec().SetFile(filepath.Join(*dir, "exec.json"))
	s.Procs().SetFile(filepath.Join(*dir, "processes.json"))
	s.URLs().SetIgnoreFile(filepath.Join(*dir, "urlignore.json"))
	s.Restrict().SetFile(filepath.Join(*dir, "restrictions.json"))
	clientPath := *client
	if clientPath == "" {
		clientPath = server.DefaultClientPackagePath()
	}
	s.SetClientPackage(clientPath)
	if *pass != "" {
		if err := s.Auth().SetPassword(*pass); err != nil {
			log.Fatalf("[服务端] 设置管理密码失败: %v", err)
		}
		log.Printf("[服务端] 管理密码已更新（%s）", filepath.Join(*dir, "admin.json"))
	}
	log.Fatal(s.ListenAndServe())
}
