import { Button } from 'antd'
import type { ButtonProps } from 'antd'

// 渐变主按钮：brand 渐变背景，其余行为与 antd Button 一致
export default function GradientButton({ className, ...rest }: ButtonProps) {
  return (
    <Button
      type="primary"
      className={['ud-gradient-btn', className].filter(Boolean).join(' ')}
      {...rest}
    />
  )
}
