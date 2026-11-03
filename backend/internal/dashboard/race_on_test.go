//go:build race

package dashboard

// raceEnabled race 检测器使 sleep/调度显著变慢，计时断言在 race 模式下失真
const raceEnabled = true
