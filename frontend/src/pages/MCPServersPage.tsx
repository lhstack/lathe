import MCPServersPanel from './MCPServersPanel'

/**
 * MCP 页（顶部导航）：**只管全局作用域**。
 *
 * 项目级 MCP 属于具体目录，入口在侧栏的目录分组里（每个项目一组按钮）：
 * 那里能直接表达「改的是哪个项目」，而这里没有当前目录可用。
 *
 * 之所以保留这一页：全局配置（<数据目录>/mcp.json）仍然需要一个落脚点，
 * 否则用户没有地方维护跨项目默认的那套服务器。
 */
export default function MCPServersPage() {
  return (
    <div className="page-pane">
      <div className="page-head">
        <div>
          <div className="page-title">MCP（全局）</div>
          <div className="page-sub">
            跨项目共享；项目级配置在对话视图的会话列里
          </div>
        </div>
      </div>
      <MCPServersPanel workDir="" lockScope="global" />
    </div>
  )
}
