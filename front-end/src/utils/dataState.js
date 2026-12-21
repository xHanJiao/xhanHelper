// 数据区四态判定：empty 表示「当前没有可渲染内容」（加载中/失败且无内容/成功但为空），
// 有内容时无条件展示 content（刷新/加载更多失败只 toast，不盖旧数据）。
export function resolveDataState({ loading, error, empty } = {}) {
  if (typeof empty !== 'boolean') {
    throw new TypeError('resolveDataState: empty must be boolean')
  }
  if (!empty) return 'content'
  if (loading) return 'loading'
  if (error) return 'error'
  return 'empty'
}
