/** Times `run` `count` times after `warmup` untimed runs and prints its median, p90 and mean, in milliseconds. */
export async function measure(name: string, run: (index: number) => unknown, count = 200, warmup = 10): Promise<{ median: number; p90: number; mean: number }> {
  for (let index = 0; index < warmup; index++) await run(index)
  const times: number[] = []
  for (let index = 0; index < count; index++) {
    const start = performance.now()
    await run(warmup + index)
    times.push(performance.now() - start)
  }
  times.sort((a, b) => a - b)
  const result = { median: times[Math.floor(count / 2)]!, p90: times[Math.floor(count * 0.9)]!, mean: times.reduce((a, b) => a + b, 0) / count }
  console.log(`${name.padEnd(48)} median ${result.median.toFixed(3).padStart(9)} ms  p90 ${result.p90.toFixed(3).padStart(9)} ms  mean ${result.mean.toFixed(3).padStart(9)} ms  (n=${count})`)
  return result
}
