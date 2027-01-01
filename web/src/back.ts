// slipd is away for a moment whenever it is updated or restarted. Everything
// that waits for it to come back does so here.

// pauseOf is how long to wait before asking for the nth time, from 0.
export const pauseOf = (n: number) => Math.min(1000 * 2 ** n, 15_000)

// untilBack asks again and again, with growing pauses, until ask says true. It
// asks at once when the window is looked at again or the network is back, and
// when the function it returns is called. stop ends it.
export function untilBack(ask: () => Promise<boolean>): { now: () => void; stop: () => void } {
  let timer: ReturnType<typeof setTimeout> | undefined
  let tries = 0
  let over = false
  let asking = false
  const wait = () => {
    clearTimeout(timer)
    timer = setTimeout(() => void now(), pauseOf(tries++))
  }
  const now = async () => {
    if (over || asking) return
    clearTimeout(timer)
    asking = true
    const back = await ask().catch(() => false)
    asking = false
    if (over) return
    if (back) stop()
    else wait()
  }
  const seen = () => { if (document.visibilityState === 'visible') void now() }
  const stop = () => {
    over = true
    clearTimeout(timer)
    window.removeEventListener('online', seen)
    document.removeEventListener('visibilitychange', seen)
  }
  window.addEventListener('online', seen)
  document.addEventListener('visibilitychange', seen)
  wait()
  return { now: () => void now(), stop }
}

// fetched gets a file of the dashboard that is needed now. While slipd is away
// it waits. When slipd answers and the file is still not there, the dashboard
// was upgraded since it was opened: renew loads it again, and says whether it
// may, which is once in a while.
export async function fetched<T>(load: () => Promise<T>, answers: () => Promise<boolean>, renew: () => boolean): Promise<T> {
  try {
    return await load()
  } catch {
    if (!(await answers().catch(() => false))) await new Promise<void>((back) => untilBack(async () => (await answers()) && (back(), true)))
  }
  try {
    return await load()
  } catch (e) {
    // Somebody may choose to stay, for what they typed.
    if (renew()) await new Promise((later) => setTimeout(later, 5000))
    throw e
  }
}
