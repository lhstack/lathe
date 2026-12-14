package shell

// CatalogQuery 返回当前平台的 shell 目录快照。
//
// configured 是持久化的 ID；为空或非法时取平台默认。
// 每次调用都重新探一遍可用性（不缓存）：装/卸 shell 后下一次
// 打开设置页就应当看到真实状态。
func CatalogQuery(configured string) Catalog {
	platform := CurrentPlatform()
	return buildCatalog(platform, configured, func(id string) (string, bool) {
		path, err := resolveFor(platform, id)
		if err != nil {
			return "", false
		}
		return path, true
	})
}

// Resolve 解析某个 ID 在当前平台的可执行文件。
func Resolve(id string) (string, error) {
	return resolveFor(CurrentPlatform(), id)
}

// ResolveEffective 解析目录里的生效 shell，返回程序路径与选项。
//
// 目录为空（机器上一个 shell 都没有）时返回错误：调用方必须把它
// 变成可读提示，而不是拿着空路径去 spawn 一个必然失败的进程。
func ResolveEffective(configured string) (Invocation, Option, error) {
	catalog := CatalogQuery(configured)
	if catalog.Effective == nil {
		return Invocation{}, Option{}, &invocationError{
			kind: "missing",
			msg:  "这台机器上没有找到可用的命令 shell，请安装 bash 或 PowerShell 后重试",
		}
	}
	program, err := Resolve(catalog.Effective.ID)
	if err != nil {
		return Invocation{}, Option{}, err
	}
	return Invocation{Program: program, Dialect: catalog.Effective.Dialect}, *catalog.Effective, nil
}
