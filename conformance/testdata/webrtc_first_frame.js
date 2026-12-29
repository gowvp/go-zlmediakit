// 在仓内播放器上增加一个真实按钮和首屏快照。保留右侧直播，便于区分首帧与后续播放。
const playFirst = document.createElement('button')
playFirst.textContent = 'Play'
document.querySelector('header').replaceChildren(playFirst)
const frozen = document.createElement('canvas')
frozen.width = 320
frozen.height = 240
document.querySelector('main').prepend(frozen)
document.body.insertBefore(document.querySelector('pre'), document.querySelector('main'))
document.querySelector('pre').style.cssText = 'padding:12px 22px 0;line-height:1.45'
let sample, session, frameCallback

// 点击在创建 offer 之前计时，与转发器和发端共用 Unix 毫秒时间。
playFirst.onclick = () => {
  sample = {click: Date.now(), frames: [], ids:new Map(), pictures:new Map()}
  session = offer('WebRTC', false)
}

// 从实际像素读出源帧号，同时核对样片底部左右色块，排除只画出条码的局部图像。
function readFirstImage(image, ctx) {
  ctx.drawImage(image, 0, 0)
  const pixels = ctx.getImageData(0, 0, 320, 240).data
  let n = 0
  for (let bit = 0; bit < 9; bit++) {
    const y = pixels[(12 * 320 + 32 + bit * 32) * 4]
    if (y > 32 && y < 223) throw Error('Invalid frame marker')
    if (y > 128) n += 1 << bit
  }
  const left = (230 * 320 + 10) * 4
  const right = (230 * 320 + 310) * 4
  if (pixels[left] < 200 || pixels[left+1] > 45 || pixels[right+1] < 200 || pixels[right+2] < 200) {
    throw Error('Incomplete image at frame ' + n)
  }
  return n
}

// 从接收轨旁路读取解码帧，保留首屏前的图像。解码回调和合成回调可以先后互换。
async function firstDecoded(track, result) {
  const copy = track.clone()
  const reader = new MediaStreamTrackProcessor({track:copy, maxBufferSize:64}).readable.getReader()
  const ctx = new OffscreenCanvas(320, 240).getContext('2d', {willReadFrequently:true})
  result.reader = reader
  try {
    for (;;) {
      const {value, done} = await reader.read()
      if (done) break
      try {
        const at = Date.now()
        const stamp = value.metadata().rtpTimestamp
        const id = readFirstImage(value, ctx)
        if (!result.decoded) Object.assign(result, {decoded:at, decodeFrame:id, decodeRTP:stamp})
        result.ids.set(stamp, id)
        if (!result.frozen) result.pictures.set(stamp, ctx.getImageData(0, 0, 320, 240))
      } finally {
        value.close()
      }
    }
  } finally {
    copy.stop()
  }
}

// 合成回调到达时视频元素可能已推进到下一帧。用提交给合成器的 RTP 时间戳关联实际像素。
function observeFirstFrame(now, meta) {
  sample.frames.push({at:Math.round(performance.timeOrigin + meta.presentationTime),
    display:Date.now(), expected:Math.round(performance.timeOrigin + meta.expectedDisplayTime),
    rtp:meta.rtpTimestamp, count:meta.presentedFrames})
  frameCallback = video.requestVideoFrameCallback(observeFirstFrame)
}

// 给本次点击创建的连接装上观察器，保证 SDP 生效之前就能看到首个解码结果。
async function firstOffer() {
  await session
  const result = sample
  pc.addEventListener('track', e => {
    if (e.track.kind === 'video') firstDecoded(e.track, result).catch(err => { result.error = err.message })
  })
  frameCallback = video.requestVideoFrameCallback(observeFirstFrame)
  return pc.localDescription.sdp
}

// 应答生效和播出是两个时点，单独记录以便分辨信令延迟和等帧延迟。
async function firstAnswer(sdp) {
  await pc.setRemoteDescription({type:'answer', sdp})
  sample.answer = Date.now()
}

// 展示当前会话的原始统计，冻结图来自首次提交合成的实际画面。
async function firstReport() {
  const {ids, pictures, reader, ...result} = sample
  const first = sample.frames[0]
  if (first && !sample.frozen && pictures.has(first.rtp)) {
    frozen.getContext('2d').putImageData(pictures.get(first.rtp), 0, 0)
    sample.frozen = true
    pictures.clear()
  }
  result.frames = sample.frames.map(f => ({...f, id:ids.get(f.rtp) ?? -1}))
  if (result.frames.some(f => f.id < 0 && Date.now()-f.display > 1000)) result.error = 'Missing decoded frame'
  if (result.frames.some(f => f.id < 0)) result.frames = []
  result.stats = await stats()
  return result
}

// 关闭前先取消视频观察，防止延迟触发的回调落到下一次连接。
async function closeFirst() {
  video.cancelVideoFrameCallback(frameCallback)
  await sample.reader.cancel()
  pc.close()
  video.srcObject = null
  document.querySelector('header').replaceChildren(playFirst)
}

// 取首次提交合成时留下的实际像素，分块编码以免把 30 万个参数一次传入函数。
function firstPixels() {
  const pixels = frozen.getContext('2d').getImageData(0, 0, 320, 240).data
  let bytes = ''
  for (let i = 0; i < pixels.length; i += 4096) {
    bytes += String.fromCharCode(...pixels.subarray(i, i + 4096))
  }
  return btoa(bytes)
}
