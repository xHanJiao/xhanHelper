/**
 * iOS Safari 切后台 / 系统打断（来电、Siri、授权弹窗）会把 AudioContext 打成
 * `interrupted`（Safari 专有）或 `closed`，`resume()` 救不回来，只能丢掉重建；
 * `suspended` 还能在用户手势里 resume。见 docs/bugs/071、076。
 */
export function graphAction(state) {
  if (state === 'interrupted' || state === 'closed') return 'rebuild'
  if (state === 'suspended') return 'resume'
  return 'ok'
}
