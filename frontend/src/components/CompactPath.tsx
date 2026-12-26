import { Button, Popover } from 'antd'
import { QuestionCircleOutlined } from '@ant-design/icons'

/** 路径只有值可收缩；完整路径也能在触屏上点开、选择和复制。 */
export default function CompactPath({ label, value }: { label?: string; value: string }) {
  return <span className="compact-path">
    {label && <span>{label}：</span>}
    <code title={value}>{value}</code>
    <Popover trigger="click" content={<code className="compact-path-detail">{value}</code>}>
      <Button type="text" size="small" aria-label={`查看完整${label ?? '路径'}`} icon={<QuestionCircleOutlined />} />
    </Popover>
  </span>
}
