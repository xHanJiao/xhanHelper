// 启动壳撤场信号：首屏内容真正就绪时由页面调用，只生效一次。
let done = false
const waiters = []

export function bootReady() {
  if (done) return
  done = true
  for (const fn of waiters.splice(0)) fn()
}

export function onBootReady(fn) {
  if (done) fn()
  else waiters.push(fn)
}
