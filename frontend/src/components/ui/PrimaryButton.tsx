import { Button } from 'antd'
import type { ButtonProps } from 'antd'

// 品牌主按钮：纯主色背景，其余行为与 antd Button 一致
export default function PrimaryButton({ className, ...rest }: ButtonProps) {
  return (
    <Button
      type="primary"
      className={['ud-primary-btn', className].filter(Boolean).join(' ')}
      {...rest}
    />
  )
}
