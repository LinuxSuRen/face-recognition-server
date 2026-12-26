// Invoked only by test-desktop-agent.py against temporary local test accounts.
const {chromium} = require('playwright-core')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

async function run() {
  const url = process.argv[2]
  const browser = await chromium.launch({executablePath: process.env.CHROME_BIN || '/usr/bin/google-chrome'})
  const page = await browser.newPage({viewport: {width: 1366, height: 1000}})
  const errors = []
  const button = name => page.getByRole('button', {name, exact: true})
  const screenshot = async name => {
    if (process.env.FRS_SCREENSHOTS) {
      await page.screenshot({path: path.join(process.env.FRS_SCREENSHOTS, name + '.png')})
    }
  }
  page.setDefaultTimeout(12000)
  page.on('pageerror', err => errors.push(err.message))
  let discovery = 0
  page.on('request', req => { if (req.url().endsWith('/guard/sources')) discovery++ })
  try {
    await page.context().addCookies([{name: 'frs_session', value: fs.readFileSync(0,'utf8'), url}])
    await page.goto(url + '/guard')
    const list = page.getByRole('region', {name: '远程桌面'})
    await list.waitFor()
    assert.match(await list.innerText(), /安全连接失败/)
    assert.match(await list.innerText(), /离线/)
    assert.match(await list.innerText(), /可选摄像头 1 台/)
    const source = page.locator('#guard-source')
    await source.selectOption('agent://desk/%2Fdev%2Fvideo0')
    for (const name of ['立即测试锁屏', '立即测试点亮', '查询锁屏状态']) assert(await button(name).isDisabled())
    for (const name of ['授信人出现时点亮屏幕','闭眼时视为不在场']) {
      assert(await page.locator('.setting-row').filter({hasText: name}).locator('input[type=checkbox]').isDisabled())
    }
    const enabled = page.locator('.setting-row').filter({hasText:'启用屏幕守护'}).locator('.slider')
    await enabled.click()
    const saved = page.waitForResponse(r => r.url().endsWith('/guard/configuration'))
    await button('保存设置').click()
    assert.equal((await saved).status(), 200)
    await page.waitForFunction(() => document.querySelector('.monitor img')?.naturalWidth === 320)
    await button('查询锁屏状态').click()
    await page.getByText('上次查询：未锁定').waitFor()
    await button('立即测试点亮').click()
    await page.getByText(/已向远程桌面 desk\s*发送点亮命令/).waitFor()
    page.once('dialog', async dialog => {
      assert.match(dialog.message(), /远程桌面 desk/)
      await dialog.dismiss()
    })
    await button('立即测试锁屏').click()
    assert.equal(discovery, 1)
    await button('刷新视频源').click()
    await page.waitForFunction(() => document.querySelector('.agents')?.getAttribute('aria-busy') === 'false')
    assert.equal(discovery, 2)
    await list.evaluate(el => el.scrollIntoView({block:'center'}))
    await screenshot('guard-agents')
    for (const width of [1366, 390, 320]) {
      await page.setViewportSize({width, height: 900})
      await list.evaluate(el => el.scrollIntoView({block:'center'}))
      assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'horizontal overflow: '+width)
      if (width === 390) await screenshot('guard-mobile')
    }
    assert.deepEqual(errors, [])
    console.log('PASS Chrome: selection, unsaved target, video, query, wake, cancelled lock, refresh, responsive layouts')
  } catch (err) {
    console.error(page.url(), errors, (await page.locator('body').innerText()).slice(0,600))
    throw err
  } finally {
    await browser.close()
  }
}
run().catch(err => { console.error(err); process.exitCode = 1 })
