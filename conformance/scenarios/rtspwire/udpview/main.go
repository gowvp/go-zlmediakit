// udpview 在官方服务的网络空间里播放，避免 Docker 端口映射把单播 UDP 发给网关。
package main

import (
	"encoding/json"
	"log"
	"os"
	"regexp"
	"time"

	"github.com/gowvp/go-zlmediakit/conformance/scenarios/rtspwire"
)

// main 仅允许本机测试端口和测试流名，将观察到的原始包交给同一套断言。
func main() {
	if len(os.Args) != 4 || !regexp.MustCompile(`^127\.0\.0\.1:[1-9][0-9]{0,4}$`).MatchString(os.Args[1]) ||
		!regexp.MustCompile(`^/(live|record)/[a-z0-9_]{1,64}(\.mp4)?$`).MatchString(os.Args[2]) || len(os.Args[3]) > 10 {
		log.Fatal("需要回环地址、测试流路径和观察时长")
	}
	period, err := time.ParseDuration(os.Args[3])
	if err != nil || period <= 0 || period > 30*time.Second {
		log.Fatal("观察时长需在 30 秒以内")
	}
	out, err := rtspwire.VideoUDP(os.Args[1], os.Args[2], period)
	if err != nil {
		log.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		log.Fatal(err)
	}
}
