-- Phase: 设计审查 3.7 审批链 order 校验
-- environments.approval_steps_config 中 order ≤ 0 的配置违反写入侧校验
--（model.ApprovalStepConfigList.Validate 要求 order 为正整数），只可能来自
-- 数据旁路。置空回退单级审批路径（expandApprovalChain 对空配置回退单级），
-- 消除「order=0 旁路使审批链退化为单级」的存量数据风险
UPDATE environments SET approval_steps_config = NULL
WHERE approval_steps_config IS NOT NULL
  AND jsonb_typeof(approval_steps_config) = 'array'
  AND EXISTS (
      SELECT 1 FROM jsonb_array_elements(approval_steps_config) AS step
      WHERE step->>'order' IS NULL OR (step->>'order')::int < 1
  );

-- 对称回滚：不可精确还原（旁路数据无业务语义），如需恢复请重新配置审批链
