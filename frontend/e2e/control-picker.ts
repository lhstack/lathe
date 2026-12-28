import { expect, type Page } from '@playwright/test'

export async function pickControlOption(page: Page, label: string, text: string) {
  await page.locator('.cc-picker:visible .ant-select').filter({ has: page.getByLabel(label, { exact: true }) }).click()
  await page.locator('.ant-select-item-option:visible').filter({ hasText: text }).first().click()
}

export async function chooseControlModel(page: Page, name: 'E2E Model' | 'Claude 测试') {
  const trigger = page.locator('.cc-model')
  await trigger.click()
  await pickControlOption(page, '主控供应商', name === 'E2E Model' ? 'E2E Provider' : 'Anthropic 测试供应商')
  await pickControlOption(page, '主控对话模型', name)
  await expect(trigger.locator('.model-trigger-name')).toHaveText(name)
  await trigger.click()
  await expect(trigger).toHaveAttribute('aria-expanded', 'false')
}
