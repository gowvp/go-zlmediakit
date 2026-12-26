// 独立测试页只使用原生 WebRTC 和播放元素，右侧显示当前会话的真实统计。
document.body.innerHTML = `<style>
body {margin:0;background:#132536;color:#e8eff6;font:16px/1.5 system-ui}
header {font-size:18px;color:#80edd2;padding:14px 22px;border-bottom:1px solid #415366}
main {display:flex;gap:24px;padding:15px 22px} video{background:#000;width:320px;height:240px}
pre {margin:0; font:15px/1.58 monospace}
</style><header></header><main><video autoplay playsinline></video><pre></pre></main>`
const video = document.querySelector('video')
let pc, channel, messages, start, firstFrame, analyser
const sink = new AudioContext()

// 每次播放创建新连接，保留浏览器的原始编码偏好，防止播放器绕过能力协商。
async function offer(title, data) {
  document.querySelector('header').textContent = title
  pc = new RTCPeerConnection()
  messages = []
  channel = data ? pc.createDataChannel('events') : null
  if (channel) channel.onmessage = event => messages.push(event.data)
  video.srcObject = new MediaStream()
  analyser = null
  pc.ontrack = event => {
    video.srcObject.addTrack(event.track)
    if (event.track.kind !== 'audio') return
    analyser = sink.createAnalyser()
    sink.createMediaStreamSource(new MediaStream([event.track])).connect(analyser)
  }
  pc.addTransceiver('audio', {direction: 'recvonly'})
  pc.addTransceiver('video', {direction: 'recvonly'})
  await pc.setLocalDescription(await pc.createOffer())
  start = performance.now()
  firstFrame = 0
  return pc.localDescription.sdp
}

// 只根据真实接收端计数判断解码，连接成功、已经选定的编码都不能代替收到帧。
async function stats() {
  const result = {ice:pc.iceConnectionState, state:pc.connectionState, ms:Math.round(performance.now()-start),
    frames:0, keys:0, samples:0, energy:0, audioPackets:0, nack:0, lost:0, channel:channel?.readyState, messages}
  const reports = await pc.getStats()
  for (const r of reports.values()) {
    if (r.type !== 'inbound-rtp') continue
    const codec = reports.get(r.codecId)
    if (r.kind === 'video') {
      Object.assign(result, {frames:r.framesDecoded, keys:r.keyFramesDecoded, codec:codec?.mimeType,
        width:r.frameWidth, height:r.frameHeight, packets:r.packetsReceived, lost:r.packetsLost,
        nack:r.nackCount, pli:r.pliCount, retransmitted:r.retransmittedPacketsReceived})
    } else {
      Object.assign(result, {audio:codec?.mimeType, rate:codec?.clockRate, audioPackets:r.packetsReceived,
        samples:r.totalSamplesReceived, energy:r.totalAudioEnergy})
    }
  }
  if (!firstFrame && video.videoWidth) firstFrame = result.ms
  if (analyser) {
    const samples = new Float32Array(analyser.fftSize)
    analyser.getFloatTimeDomainData(samples)
    result.peak = Math.max(...samples.map(Math.abs))
  }
  result.firstFrame = firstFrame
  result.presented = video.getVideoPlaybackQuality().totalVideoFrames
  return result
}

// 将现场值显示在播放元素旁，方便将截图与日志逐项核对。
async function show() {
  const s = await stats()
  document.querySelector('pre').textContent = [
    'ICE ' + s.ice + '  /  PC ' + s.state,
    s.codec + '   ' + s.width + ' × ' + s.height,
    'Decoded ' + s.frames + '   Keyframes ' + s.keys,
    'RTP ' + s.packets + '   Lost ' + s.lost + '   NACK ' + s.nack,
    (s.audio || 'No inbound audio') + '   ' + (s.rate || 0) + ' Hz',
    'Samples ' + s.samples + '   Packets ' + s.audioPackets,
    'Elapsed ' + s.ms + ' ms',
    'Play SCTP ' + (s.channel || '—'),
    [roomReply && 'TURN ' + roomReply, ...s.messages].filter(Boolean).join('  ')
  ].join('\n')
  return s
}

let signal, peer, link, roomReply, bye

// 在两个独立浏览器里分别注册，等待服务端的事务应答后才能呼叫。
async function register(port, room, relay) {
  signal = new WebSocket('ws://127.0.0.1:' + port + '/signaling')
  await new Promise((resolve, reject) => {
    signal.onopen = resolve
    signal.onerror = () => reject(new Error('WebSocket failed'))
  })
  // 两端都只用隔离实例的中继，避免宿主机不同网卡和 mDNS 影响候选选择。
  peer = new RTCPeerConnection({iceTransportPolicy:'relay', iceServers:[{
    urls:'turn:127.0.0.1:' + relay + '?transport=udp',username:'rtc14',credential:'rtc14secret'
  }]})
  roomReply = ''
  bye = null
  return new Promise((resolve, reject) => {
    signal.onmessage = event => {
      const msg = JSON.parse(event.data)
      if (msg.method === 'register') {
        if (msg.class !== 'accept' || msg.room_id !== room || msg.transaction_id !== room) {
          reject(new Error('register failed for ' + room))
        } else resolve(true)
      } else if (msg.method === 'bye') {
        bye = msg
      } else if (msg.method === 'call') {
        receiveCall(msg).catch(err => {roomReply = err.toString()})
      }
    }
    signal.send(JSON.stringify({class:'request',method:'register',room_id:room,transaction_id:room}))
  })
}

// 等本地候选收齐后通过房间转送 SDP，保证数据通道用的是两个浏览器自己的连接。
async function roomSDP() {
  await peer.setLocalDescription()
  if (peer.iceGatheringState !== 'complete') {
    await new Promise(resolve => {
      peer.onicegatheringstatechange = () => {
        if (peer.iceGatheringState === 'complete') resolve()
      }
    })
  }
  if (!peer.localDescription.sdp.includes(' typ relay')) throw Error('no TURN candidate')
  return peer.localDescription.sdp
}

// 由访问端建立数据通道，在通道打开后发送内容，等待另一端回送才算成功。
async function startCall() {
  link = peer.createDataChannel('room')
  link.onopen = () => link.send('visitor')
  link.onmessage = event => {roomReply = event.data}
  signal.send(JSON.stringify({class:'request',method:'call',transaction_id:'meeting',room_id:'host',
    guest_id:'guest',app:'live',stream:'room',type:'play',vhost:'__defaultVhost__',sdp:await roomSDP()}))
}

// 必须先核对访客和事务再应答，禁止用别的房间的回包作为接通证明。
async function receiveCall(msg) {
  if (msg.room_id !== 'host' || msg.guest_id !== 'guest' || msg.transaction_id !== 'meeting') throw Error('unexpected call')
  if (msg.class === 'request') {
    peer.ondatachannel = e => {
      link = e.channel
      link.onmessage = event => {
        roomReply = event.data
        link.send('host:' + event.data)
      }
    }
    await peer.setRemoteDescription({type:'offer',sdp:msg.sdp})
    signal.send(JSON.stringify({...msg,class:'accept',sdp:await roomSDP()}))
  } else if (msg.class === 'accept') {
    await peer.setRemoteDescription({type:'answer',sdp:msg.sdp})
  } else throw Error('call rejected')
}

let upload

// 将正在播放的真实视频轨道再次推送，拥塞由回环链路施加，编码与带宽估计都交给浏览器。
async function relayOffer() {
  upload = new RTCPeerConnection()
  upload.addTransceiver(video.srcObject.getVideoTracks()[0], {direction:'sendonly'})
  await upload.setLocalDescription(await upload.createOffer())
  return upload.localDescription.sdp
}

// 只记录被选定的候选对和实际发出的帧数，区分发送目标码率与传输层带宽估计。
async function uplinkStats() {
  const reports = await upload.getStats()
  const state = {}
  for (const row of reports.values()) {
    if (row.type === 'transport') state.bps = reports.get(row.selectedCandidatePairId)?.availableOutgoingBitrate
    if (row.type === 'outbound-rtp') Object.assign(state, {target:row.targetBitrate, frames:row.framesSent, nack:row.nackCount})
  }
  return state
}
