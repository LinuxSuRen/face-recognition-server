# 多个用户共用一台 Face 服务

每台电脑运行一个桌面用户权限的 [Desktop Agent](https://github.com/LinuxSuRen/desktop-agent)，从登录会话向 Face 建立出站 gRPC 长连接。只有 Face 需要模型和 ONNX Runtime。每台设备单独选择摄像头、可信账号和守护策略。Agent 不需要固定地址，也不需要开放入站端口。

此模式要求 Face 和 Agent 都包含 `fleet.v1`。Agent v0.1.0 仅支持原有的[单目标直连模式](desktop-agent.md)。不要将同一台电脑同时配置为旧守护和新设备，否则两个守护任务可能争用摄像头或重复锁屏。

## 1. 部署 Face

1. 使用带模型、ONNX Runtime 和生产 Web 资源的 Face 服务，开启账号登录。配置独立于 Web 的设备端口。例如，服务器局域网 IP 为 `192.168.1.100`，内网域名为 `face.example.org`：

   ```sh
   export FACE_RECOGNITION_FLEET_ADDR=:9444
   export FACE_RECOGNITION_FLEET_HOSTS=face.example.org,192.168.1.100
   ./server
   ```

   `FLEET_HOSTS` 填客户端实际访问的 DNS 名或 IP，不填协议、端口或网段。默认仅签发给 localhost 和 127.0.0.1。重启时重新签发服务端证书，保留原 CA。容器需额外发布 `9444:9444/tcp`，并持久化整个数据库目录，而不是仅挂载 SQLite 文件。只向可信网络或 VPN 放行此端口；使用四层透传，不能由普通 HTTP 反代终止这里的 mTLS。

   也可以不设置环境变量，直接在 Web 界面开启：管理员进入「设备管理」→「设备服务设置」，填写地址与证书域名并保存，监听立即生效、无需重启。环境变量仅在数据库尚无配置时作为首次引导的默认值；界面保存后以界面配置为准。
2. Web 使用 Face 自身的 HTTPS 服务（直接访问本机回环地址可用 HTTP）。注册令牌接口不会信任任意的转发头。为每人创建独立登录账号，不共享管理员账号。保持服务器与电脑系统时间同步。
3. 将数据库和同目录的 `<数据库路径>.fleet/authority.pem` 一起加密备份。后者包含私有 CA 密钥，权限应仅限服务账号，不可发给客户端。丢失 CA 后需要重新注册。设备证书有效期最多一年，当前版本到期前需吊销并重新注册；没有自动续期。

## 2. 每个人注册自己的电脑

1. 登录 Face，进入「我的人脸」录入本人的样本，或由管理员绑定已有员工身份。进入「我的设备」（管理员为「设备管理」）→「添加设备」→「生成一次性令牌」。令牌有效期 10 分钟，绑定当前账号；其中含有服务 CA 信任信息，请只从可信的 Face 页面取得，不要使用他人发来的令牌。
2. 电脑安装 FFmpeg，授予必要的摄像头和桌面操作权限。在自己的桌面会话中执行：

   ```sh
   desktop-agent register --server https://face.example.org:9444 --name '办公电脑' --allow camera,lock,locked,wake
   desktop-agent start
   ```

   按提示粘贴令牌，不要把它写进参数或脚本。终端可能回显，避免录屏或共享窗口。私钥在本机生成，设备身份保存在操作系统用户配置目录下的 `desktop-agent/fleet.json`，不同设备不要复制同一份。自定义路径时，所有命令都使用相同的 `--config PATH`。未传 `--allow` 时只允许锁屏和查询锁定状态。`camera` 允许按策略采集，`wake` 仅点亮，不解锁。Face 无法扩大本机授权。
3. 刷新设备列表，确认摄像头、在线状态和本机授权。打开「守护策略」，选择摄像头并启用。首次使用建议先设置较长延迟。新设备默认不拍摄。每个人可重复上述步骤添加自己的其他电脑。
4. 可选：确认前台正常工作后执行 `desktop-agent autostart enable`，下次用户登录时启动。`desktop-agent autostart disable` 只取消自启动，不结束已运行进程。Linux 使用 XDG、macOS 使用 LaunchAgent、Windows 使用当前用户的 Run 项。以操作系统实际支持的权限为准，例如 Wayland 可能不支持点亮。

## 3. 如何判定和隔离

- 普通用户只能列出自己的设备、配置策略、手动锁屏或亮屏、查看本人审计及吊销。管理员可以汇总所有设备、修改策略和吊销，但设备接口不允许手动控制其他人的电脑、查询其屏幕锁定状态或查看其事件。管理员修改策略**会影响**其自动动作，因此仍应限制管理员权限。
- 每台电脑默认信任所有者。在「守护策略 → 信任的人」按姓名或用户名搜索，可从下拉列表勾选最多 32 个额外启用账号。移除人员时点击已选姓名旁的 ×，然后保存策略。加入信任不授予管理或查看画面的权限。匹配时先比较启用账号的有效样本，再应用设备名单；相同最高分属于不同账号时不授予信任。仅注册为员工而未关联账号不会自动获得信任。
- `no_known_face`（默认）：无人或没有可信人员时触发；`unknown_face`：画面有人脸且没有可信人员时触发；`no_face`：没有人脸时触发。延迟 1–60 秒，冷却 5–3600 秒，每秒 1–5 帧。自动亮屏默认关闭，仅在本轮守护自动锁屏成功后，可信人员返回且未同时检测到陌生人时尝试。没有自动解锁。
- 仅设备所有者可点击「分析画面」，查看本机当前人脸框、信任判定、倒计时和最近一次自动锁屏结果。画面与判定按分析编号配对，每秒刷新。关闭弹窗或隐藏页面即停止预览；服务端短时内存缓存停止刷新约 4 秒后释放，设备断开或更换策略时失效。管理员不能查看他人的分析画面。
- 「事件记录」保留每台设备最近 200 条事件。自动锁屏记录包含当时的规则、触发时的观测结果、连续满足条件的时长、延迟和执行结果；升级前的旧记录不补写原因。当前画面不是锁屏时的历史画面。设备守护不保存图片或视频，不提供桌面截屏、音频、远程命令行或人脸登录。已录入的人脸样本和旧版员工、单机守护接口仍遵循各自的原有存储与权限规则。
- 一个 Face 进程共享推理引擎，按设备轮转，每设备只排队最新一帧（最大 2 MiB），最多同时调度 64 个守护任务；这是资源保护上限，**不是吞吐承诺**。容量不足不启动额外采集，每次心跳重试。按实际模型和硬件从 1 FPS 小规模试运行。推理超时、设备离线或策略更新不会沿用旧的在场判定。
- 心跳间隔约 10 秒，失联 35 秒后结束通道；Agent 以 1–30 秒退避重连。断网不会回退为控制服务器本机，不缓存离线指令。请保留操作系统原有锁屏策略。换机或遗失时在设备列表吊销；原证书无法重新连接。恢复需要新的注册令牌和全新身份文件。

## 4. 诊断与测试

无法注册时检查 Face HTTPS、设备端口、证书 SAN、令牌来源/有效期及两端时钟。在线但守护异常时检查推理引擎就绪状态、FFmpeg、操作系统授权、摄像头是否被占用、`camera` 和 `lock` 能力，以及自动亮屏所需的 `wake`。不要通过关闭 TLS 校验排障。停用整个功能可先关闭策略，再移除 `FACE_RECOGNITION_FLEET_ADDR` 并重启。

Linux 集成测试使用独立临时数据库、真实 gRPC/TLS 和三个 Agent 进程。测试只读取 `/dev/video0` 的节点和 sysfs 元数据（可用虚拟 V4L2），用隔离 PATH 中的模拟程序代替真实摄像头、锁屏和亮屏。使用有授权的单人测试照片，不使用生产数据。设置绝对路径：

```sh
export FRS_SERVER_BIN=/path/to/server FRS_AGENT_BIN=/path/to/desktop-agent
export FACE_RECOGNITION_MODELS=/path/to/models FACE_RECOGNITION_ORT_LIB=/path/to/libonnxruntime.so
export FRS_TEST_IMAGE=/path/to/test-face.jpg
python3 scripts/test-fleet.py
# 额外要求嵌入生产 UI、Node 可加载 playwright-core 且已安装 Chrome
FRS_BROWSER_TEST=1 CHROME_BIN=/usr/bin/google-chrome python3 scripts/test-fleet.py
```

回归：两个仓库分别执行 `go test -race ./...` 和 `go vet ./...`。传输协议见 `internal/fleet/pb/fleet.proto`，与 Agent 的 `api/fleet/fleet.proto` 保持一致。更改协议时在各自目录执行 `protoc --go_out=paths=source_relative:. --go-grpc_out=paths=source_relative:. fleet.proto`。跨机器上线前需在两台真实电脑上验证 DNS、防火墙、时钟、用户登录启动、系统锁定与亮屏权限。
