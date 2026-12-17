//go:build ignore

// 生成 Windows 资源段与应用图标。
//
// 用法（在仓库根目录）：
//
//	go run build/winres/main.go
//
// 产出三份文件，都由本文件唯一确定，不允许手工编辑：
//   - build/appicon.png        256x256 源图，wails 约定位置
//   - build/windows/icon.ico   多尺寸 ico，供 `wails build` 使用
//   - rsrc_windows_{amd64,arm64}.syso 模块根下的资源对象，go build 按架构自动链接
//
// `.syso` 是二进制产物，但它是「可执行文件带图标」的唯一途径：
// Go 没有运行期改 EXE 图标的入口，资源必须在链接期注入。
// 图标与清单都在这里生成而不是从别处拷贝，是为了让「图什么样」有单一来源。
package main

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

// 配色取自界面（frontend/src/index.css 的 --bg-root / --accent / --text-primary）。
var (
	iconBgFar  = color.NRGBA{R: 0x16, G: 0x16, B: 0x1a, A: 0xff}
	iconBgNear = color.NRGBA{R: 0x2b, G: 0x2f, B: 0x3b, A: 0xff}
	iconAccent = color.NRGBA{R: 0x5b, G: 0x8d, B: 0xef, A: 0xff}
	iconInk    = color.NRGBA{R: 0xe6, G: 0xea, B: 0xf2, A: 0xff}
)

// appVersion 是写进 exe 资源段的版本号（FileVersion 与 ProductVersion 同值）。
//
// 必须与仓库版本标签（v0.0.1）、frontend/package.json 的 version 一致：
// 两处飘开后，右键属性里看到的版本与发布标签会各说各话。
var appVersion = [4]uint16{0, 0, 1, 0}

// appVersionString 是 appVersion 的字符串形式，由它派生而不是另写一份字面量。
//
// VERSIONINFO 有两个面：固定区的 [4]uint16 数值，和字符串表里的 "FileVersion" /
// "ProductVersion" 键。资源管理器「文件版本」「产品版本」两栏读的是字符串键——
// 只赋固定区字段会让产品版本栏留空，只有文件版本能显示。
func appVersionString() string {
	if release := strings.TrimSpace(os.Getenv("LATHE_VERSION")); release != "" {
		parts := strings.Split(release, ".")
		if len(parts) == 3 {
			if _, err := strconv.ParseUint(parts[0], 10, 16); err == nil {
				if _, err := strconv.ParseUint(parts[1], 10, 16); err == nil {
					if _, err := strconv.ParseUint(parts[2], 10, 16); err == nil {
						return release + ".0"
					}
				}
			}
		}
		fail(fmt.Errorf("LATHE_VERSION must be numeric major.minor.patch: %q", release))
	}
	return fmt.Sprintf("%d.%d.%d.%d", appVersion[0], appVersion[1], appVersion[2], appVersion[3])
}

const (
	// size 是输出图标的边长；ico 的各个尺寸都从这张图缩出来。
	size = 256
	// supersample 是超采样倍数：几何形状在这里硬判定，
	// 靠放大后缩回得到抗锯齿，避免 16px 下一圈锯齿。
	supersample = 4
)

// 归一化几何参数（相对边长），与具体像素尺寸无关。
const (
	cornerRadius = 0.215 // 圆角半径
	hexRadius    = 0.315 // 六角环外接圆半径
	hexStroke    = 0.068 // 六角环线宽（半宽）：16px 下约 1.1px，再细就糊
	axisRadius   = 0.115 // 中心轴点半径
)

// appIcon 画应用图标：圆角底板 + 六角环 + 中心轴点。
//
// 为什么是六角环而不是圆环加横杆：圆环套一根横贯的横杆，在白底任务栏里
// 会被读成「禁止通行」标志，与产品语义相反。六角环是机械件的通用形状，
// 加上中心轴点后在小尺寸下仍能分辨，也不会被误读。
func appIcon() *image.NRGBA {
	hi := drawIcon(size * supersample)
	return downsample(hi, supersample)
}

// drawIcon 在 side×side 的画布上按归一化坐标绘制。
func drawIcon(side int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for y := 0; y < side; y++ {
		for x := 0; x < side; x++ {
			// 归一化到 [0,1)，所有几何判定都在这个空间里做。
			u := (float64(x) + 0.5) / float64(side)
			v := (float64(y) + 0.5) / float64(side)

			if roundedRectSDF(u, v) > 0 {
				// 圆角外保持透明，任务栏与资源管理器按形状显示。
				img.Set(x, y, color.NRGBA{})
				continue
			}

			// 底板：左上偏亮、右下偏暗，纯平色块在深色任务栏里会显得塌。
			img.Set(x, y, mix(iconBgNear, iconBgFar, (u+v)/2))

			hex := math.Abs(hexagonSDF(u, v, hexRadius))
			switch {
			case hex <= hexStroke/2:
				img.Set(x, y, iconAccent)
			case math.Hypot(u-0.5, v-0.5) <= axisRadius:
				img.Set(x, y, iconInk)
			}
		}
	}
	return img
}

// roundedRectSDF 返回点到「居中圆角正方形」边界的距离：内部为负，外部为正。
func roundedRectSDF(u, v float64) float64 {
	const half = 0.5
	qx := math.Abs(u-half) - (half - cornerRadius)
	qy := math.Abs(v-half) - (half - cornerRadius)
	outside := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	inside := math.Min(math.Max(qx, qy), 0)
	return outside + inside - cornerRadius
}

// hexagonSDF 返回点到正六边形边界的距离：内部为负，外部为正。
//
// 标准做法（iq 的六边形距离函数）：先把点折到第一象限，
// 再减去一条斜边的投影，最后落到「斜边 + 竖边」两段距离上。
func hexagonSDF(u, v, radius float64) float64 {
	// 换算到以中心为原点，并把半径换算成内切半径。
	px := math.Abs(u - 0.5)
	py := math.Abs(v - 0.5)
	const kx, ky = -0.8660254037844386, 0.5 // -sin60, cos60
	const kz = 0.5773502691896257           // tan30

	d := kx*px + ky*py
	if d < 0 {
		// 反射到斜边另一侧：只有落在斜边外侧的点才需要翻折。
		px -= 2 * d * kx
		py -= 2 * d * ky
	}
	px -= clampF(px, -kz*radius, kz*radius)
	py -= radius
	return math.Hypot(px, py) * signOf(py)
}

func clampF(value, low, high float64) float64 {
	return math.Min(math.Max(value, low), high)
}

// signOf 返回 -1 / 0 / 1，用于把距离函数的符号带出来。
func signOf(value float64) float64 {
	switch {
	case value > 0:
		return 1
	case value < 0:
		return -1
	default:
		return 0
	}
}

// mix 在两色之间线性插值；t=0 取 a，t=1 取 b。
func mix(a, b color.NRGBA, t float64) color.NRGBA {
	t = clampF(t, 0, 1)
	blend := func(x, y uint8) uint8 {
		return uint8(float64(x)*(1-t) + float64(y)*t)
	}
	return color.NRGBA{R: blend(a.R, b.R), G: blend(a.G, b.G), B: blend(a.B, b.B), A: 0xff}
}

// downsample 做 factor×factor 的盒式平均，把超采样画布缩回目标尺寸。
//
// 只对 alpha 做加权平均：透明边缘若直接平均 RGB，
// 会在圆角处混进一圈灰边（预乘问题）。
func downsample(src *image.NRGBA, factor int) *image.NRGBA {
	bounds := src.Bounds()
	w := bounds.Dx() / factor
	h := bounds.Dy() / factor
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var sumA, sumR, sumG, sumB float64
			for dy := 0; dy < factor; dy++ {
				for dx := 0; dx < factor; dx++ {
					r, g, b, a := src.At(x*factor+dx, y*factor+dy).RGBA()
					// RGBA() 返回的是预乘后的 16 位值，按 alpha 还原成非预乘。
					af := float64(a) / 0xffff
					sumA += af
					if af > 0 {
						sumR += float64(r) / 0xffff
						sumG += float64(g) / 0xffff
						sumB += float64(b) / 0xffff
					}
				}
			}
			n := float64(factor * factor)
			alpha := sumA / n
			if alpha <= 0 {
				dst.Set(x, y, color.NRGBA{})
				continue
			}
			dst.Set(x, y, color.NRGBA{
				R: toByte(sumR / sumA),
				G: toByte(sumG / sumA),
				B: toByte(sumB / sumA),
				A: toByte(alpha),
			})
		}
	}
	return dst
}

func toByte(value float64) uint8 {
	scaled := math.Round(clampF(value, 0, 1) * 255)
	return uint8(scaled)
}

func main() {
	root, err := repoRoot()
	if err != nil {
		fail(err)
	}

	img := appIcon()
	pngBytes, err := encodePNG(img)
	if err != nil {
		fail(err)
	}

	appicon := filepath.Join(root, "build", "appicon.png")
	if err := os.WriteFile(appicon, pngBytes, 0o644); err != nil {
		fail(err)
	}
	fmt.Println("wrote", appicon)

	// ico 与 syso 用同一份源图，保证「exe 图标」与「托盘图标」不会长得不一样。
	icon, err := winres.NewIconFromResizedImage(img, []int{256, 128, 64, 48, 32, 16})
	if err != nil {
		fail(err)
	}

	icoPath := filepath.Join(root, "build", "windows", "icon.ico")
	if err := os.MkdirAll(filepath.Dir(icoPath), 0o755); err != nil {
		fail(err)
	}
	icoFile, err := os.Create(icoPath)
	if err != nil {
		fail(err)
	}
	if err := icon.SaveICO(icoFile); err != nil {
		_ = icoFile.Close()
		fail(err)
	}
	if err := icoFile.Close(); err != nil {
		fail(err)
	}
	fmt.Println("wrote", icoPath)

	for _, arch := range []winres.Arch{winres.ArchAMD64, winres.ArchARM64} {
		sysoPath := filepath.Join(root, "rsrc_windows_"+string(arch)+".syso")
		if err := writeResourceObject(sysoPath, icon, arch); err != nil {
			fail(err)
		}
		fmt.Println("wrote", sysoPath)
	}
}

// writeResourceObject 生成 go build 会自动链接的资源对象。
//
// 图标必须挂在资源 ID 3（即 RT_ICON 的数值）：
// Wails 创建主窗口时用 `LoadIconWithResourceID(instance, winc.AppIconID)` 取图标，
// 而 AppIconID 写死为 3。换任何其它 ID，托盘图标有、标题栏与任务栏就是空白。
// 这也是 `wails build` 自己写死资源的方式（它同样传 RT_ICON 作为组图标 ID）。
//
// 清单里必须保留 DPI 感知：宿主是无控制台的 GUI 程序，
// 少了它，高分屏下整个窗口会被系统位图拉伸成模糊的一团。
func writeResourceObject(path string, icon *winres.Icon, arch winres.Arch) error {
	rs := winres.ResourceSet{}
	if err := rs.SetIcon(winres.RT_ICON, icon); err != nil {
		return fmt.Errorf("set icon: %w", err)
	}

	// SetFileVersion / SetProductVersion 同时写固定区与字符串键，两者必须成对，
	// 否则资源管理器只看得见文件版本、产品版本栏空白。
	vi := version.Info{}
	vi.SetFileVersion(appVersionString())
	vi.SetProductVersion(appVersionString())

	// Set 返回 error，但这些键都是常量，失败只可能是库自身缺陷，直接上报。
	if err := vi.Set(version.LangNeutral, version.ProductName, "Lathe"); err != nil {
		return err
	}
	if err := vi.Set(version.LangNeutral, version.FileDescription, "Lathe"); err != nil {
		return err
	}
	rs.SetVersionInfo(vi)

	rs.SetManifest(winres.AppManifest{
		ExecutionLevel:      winres.AsInvoker,
		DPIAwareness:        winres.DPIPerMonitorV2,
		UseCommonControlsV6: true,
		LongPathAware:       true,
	})

	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	if err := rs.WriteObject(out, arch); err != nil {
		return fmt.Errorf("write resource object: %w", err)
	}
	return nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	return buf.Bytes(), nil
}

// repoRoot 从当前目录向上找 go.mod，避免只能在仓库根目录运行。
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "winres:", err)
	os.Exit(1)
}
