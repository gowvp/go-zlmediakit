package tlsprobe

// probeStep 生成一个握手探测步骤，步骤名用 SNI（空 SNI 记为 "(none)"）。
func probeStep(sni string) Step {
	name := sni
	if name == "" {
		name = "(none)"
	}
	return Step{Name: name, Kind: StepProbe, Probe: Probe{SNI: sni}}
}

// versionStep 生成一个限定协议版本和套件的探测步骤。
func versionStep(name, min, max string, ciphers ...string) Step {
	return Step{Name: name, Kind: StepProbe, Probe: Probe{Min: min, Max: max, Ciphers: ciphers}}
}

// sniSteps 把一组 SNI 依次变成探测步骤。
func sniSteps(snis ...string) []Step {
	steps := make([]Step, 0, len(snis))
	for _, s := range snis {
		steps = append(steps, probeStep(s))
	}
	return steps
}

// Scenarios 返回全部对照场景。场景的步骤和证书文件固定，官方版金样和 Go 版测试共用这一份定义。
func Scenarios() []Scenario {
	return []Scenario{
		fileSingle(), fileNoCN(), fileKeyFirst(), fileP12(),
		fileInvalid("file-no-key", "nokey.pem"),
		fileInvalid("file-mismatch", "mismatch.pem"),
		fileInvalid("file-garbage", "garbage.pem"),
		fileInvalid("file-truncated", "truncated.pem"),
		fileInvalid("file-p12-password", "p12-pass.p12"),
		dirMulti(), reloadScenario(), protocolEC(), protocolRSA(),
	}
}

// fileSingle 是 -s 指向单个 pem 文件：任何 SNI 都拿到这张证书（它既是默认证书也是唯一证书）。
func fileSingle() Scenario {
	return Scenario{Name: "file-single", Mode: ModeFile,
		Files: []FileSpec{{Src: "single.pem", Dst: "single.pem"}},
		Steps: sniSteps("single.example.com", "other.example.com", "SINGLE.EXAMPLE.COM", "")}
}

// fileNoCN 是证书 subject 没有 CN：登记为空主机证书，没有默认 CN 时兜底，所有 SNI 都拿到它。
func fileNoCN() Scenario {
	return Scenario{Name: "file-nocn", Mode: ModeFile,
		Files: []FileSpec{{Src: "nocn.pem", Dst: "nocn.pem"}},
		Steps: sniSteps("anything.example.com", "")}
}

// fileKeyFirst 是私钥在前、证书在后的 pem。
func fileKeyFirst() Scenario {
	return Scenario{Name: "file-keyfirst", Mode: ModeFile,
		Files: []FileSpec{{Src: "keyfirst.pem", Dst: "keyfirst.pem"}},
		Steps: sniSteps("keyfirst.example.com", "")}
}

// fileP12 是空口令的 p12 文件。
func fileP12() Scenario {
	return Scenario{Name: "file-p12", Mode: ModeFile,
		Files: []FileSpec{{Src: "p12.p12", Dst: "p12.p12"}},
		Steps: sniSteps("p12.example.com", "")}
}

// fileInvalid 是证书文件无效（缺私钥、不匹配、垃圾、截断、p12 带口令）：加载失败，没有任何证书，握手必须失败。
func fileInvalid(name, src string) Scenario {
	return Scenario{Name: name, Mode: ModeFile,
		Files: []FileSpec{{Src: src, Dst: src}},
		Steps: sniSteps("exact.example.com", "")}
}

// dirMulti 是 -s 指向文件夹：含 pem 链、p12、无效文件、隐藏文件和子目录里的证书。
// 隐藏文件和子目录里的证书不会被加载；哪个是默认证书取决于 readdir 顺序，由金样记录。
func dirMulti() Scenario {
	return Scenario{Name: "dir-multi", Mode: ModeDir,
		Files: []FileSpec{
			{Src: "exact.pem", Dst: "exact.pem"}, {Src: "wild.pem", Dst: "wild.pem"},
			{Src: "p12.p12", Dst: "p12.p12"}, {Src: "garbage.pem", Dst: "garbage.pem"},
			{Src: "nokey.pem", Dst: "nokey.pem"}, {Src: "hidden.pem", Dst: ".hidden.pem"},
			{Src: "sub.pem", Dst: "subdir/sub.pem"},
		},
		Steps: sniSteps("exact.example.com", "p12.example.com", "a.wild.example.com", "A.WILD.EXAMPLE.COM",
			"a.b.wild.example.com", "wild.example.com", "x.wild.example.com.wild.example.com",
			"EXACT.example.com", "hidden.example.com", "sub.example.com", "unknown.example.com", ""),
	}
}

// reloadScenario 验证热加载：先加载 single，再换成 second 并触发重载；
// 旧连接不断，新连接拿到新证书，被换掉的 single 仍然在表里（只增不删）；删掉文件再重载，证书也还在。
func reloadScenario() Scenario {
	return Scenario{Name: "reload", Mode: ModeDir,
		Files: []FileSpec{{Src: "single.pem", Dst: "cert.pem"}},
		Steps: append(append(sniSteps("single.example.com", "second.example.com", ""),
			Step{Name: "hold-before", Kind: StepHold, Probe: Probe{SNI: "single.example.com"}},
			Step{Kind: StepCopy, File: FileSpec{Src: "second.pem", Dst: "cert.pem"}},
			Step{Kind: StepReload}),
			append(sniSteps("single.example.com", "second.example.com", ""),
				Step{Name: "hold-after-reload", Kind: StepCheck, Hold: "hold-before"},
				Step{Kind: StepRemove, File: FileSpec{Dst: "cert.pem"}},
				Step{Kind: StepReload},
				Step{Name: "after-remove-single", Kind: StepProbe, Probe: Probe{SNI: "single.example.com"}},
				Step{Name: "after-remove-second", Kind: StepProbe, Probe: Probe{SNI: "second.example.com"}})...),
	}
}

// protocolSteps 是协议版本与套件的探针：旧版本、非 ECDHE、CBC 套件应被拒绝，ECDHE+GCM/CHACHA20 与 TLS 1.3 应通过。
func protocolSteps() []Step {
	return []Step{
		versionStep("tls1.0", "TLS1.0", "TLS1.0"),
		versionStep("tls1.1", "TLS1.1", "TLS1.1"),
		versionStep("tls1.2-default", "TLS1.2", "TLS1.2"),
		versionStep("tls1.3", "TLS1.3", "TLS1.3"),
		versionStep("ecdsa-aes128-gcm", "TLS1.2", "TLS1.2", "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"),
		versionStep("ecdsa-aes256-gcm", "TLS1.2", "TLS1.2", "TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384"),
		versionStep("ecdsa-chacha20", "TLS1.2", "TLS1.2", "TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256"),
		versionStep("ecdsa-aes128-cbc", "TLS1.2", "TLS1.2", "TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA"),
		versionStep("rsa-aes128-gcm", "TLS1.2", "TLS1.2", "TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256"),
		versionStep("rsa-aes256-gcm", "TLS1.2", "TLS1.2", "TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384"),
		versionStep("rsa-chacha20", "TLS1.2", "TLS1.2", "TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256"),
		versionStep("rsa-aes128-cbc", "TLS1.2", "TLS1.2", "TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA"),
		versionStep("rsa-kx-gcm", "TLS1.2", "TLS1.2", "TLS_RSA_WITH_AES_128_GCM_SHA256"),
	}
}

// protocolEC 用 EC 证书验证协议与套件限制。
func protocolEC() Scenario {
	return Scenario{Name: "protocol-ec", Mode: ModeFile,
		Files: []FileSpec{{Src: "single.pem", Dst: "single.pem"}}, Steps: protocolSteps()}
}

// protocolRSA 用 RSA 证书验证协议与套件限制。
func protocolRSA() Scenario {
	return Scenario{Name: "protocol-rsa", Mode: ModeFile,
		Files: []FileSpec{{Src: "p12.p12", Dst: "p12.p12"}}, Steps: protocolSteps()}
}
