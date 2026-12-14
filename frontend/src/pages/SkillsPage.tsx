import SkillsPanel from './SkillsPanel'

/**
 * 技能页（顶部导航）：**只管全局作用域**。
 *
 * 项目级技能属于具体目录，入口在侧栏的目录分组里：
 * 那里能直接表达「装进哪个项目」，而这里没有当前目录可用。
 *
 * 保留这一页是因为全局技能（<数据目录>/skills）仍需要落脚点：
 * 跨项目通用的技能放这里，项目专属的从侧栏导入。
 */
export default function SkillsPage() {
  return (
    <div className="page-pane">
      <div className="page-head">
        <div>
          <div className="page-title">技能（全局）</div>
          <div className="page-sub">
            跨项目共享；项目级技能在对话视图的会话列里
          </div>
        </div>
      </div>
      <SkillsPanel workDir="" lockScope="global" />
    </div>
  )
}
