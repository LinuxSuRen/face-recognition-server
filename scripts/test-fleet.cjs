// Called by test-fleet.py with disposable local sessions. Never capture tokens.
const {chromium} = require('playwright-core')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')

async function run() {
  const browser = await chromium.launch({executablePath: process.env.CHROME_BIN || '/usr/bin/google-chrome'})
  const url = process.argv[2]
  const errors = []
  try {
    for (const [role,value] of JSON.parse(fs.readFileSync(0,'utf8')).entries()) {
      const page = await browser.newPage({viewport:{width:1366,height:960}})
      page.setDefaultTimeout(6000)
      page.on('pageerror', e => errors.push(e.message))
      await page.context().addCookies([{name:'frs_session',value,url}])
      await page.goto(url+'/devices')
      const rows = page.locator('.devices article')
      const laptop = rows.filter({hasText:'laptop'})
      const btn = (name, parent=page) => parent.getByRole('button',{name,exact:true})
      async function shot(name) {
        if (process.env.FRS_SCREENSHOTS) await page.screenshot({path:path.join(process.env.FRS_SCREENSHOTS,name+'.png'),fullPage:true})
      }
      await laptop.waitFor()
      assert.equal(await rows.count(),role===0?2:3)
      assert.equal(await btn('立即锁屏').count(),role===0?2:0)
      assert.equal(await btn('事件记录').count(),role===0?2:0)
      await shot(role===0?'fleet-user':'fleet-admin')
      for (const width of [390,320,1366]) {
        await page.setViewportSize({width,height:900})
        assert(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'overflow '+width)
        if (!role && width===390) await shot('fleet-mobile')
      }
      if (!role) {
        await btn('添加设备').click()
        await btn('生成一次性令牌').click()
        const token=page.locator('textarea[aria-label="一次性令牌"]')
        await token.waitFor()
        assert((await token.inputValue()).startsWith('v1.'))
        await btn('收起注册指南').click()
        await token.waitFor({state:'detached'})
        await btn('守护策略',laptop).click()
        await shot('fleet-policy')
        await btn('保存策略').click()
        await page.getByText('守护策略已保存').waitFor()
        await btn('点亮屏幕',laptop).click()
        await page.getByText(/已点亮屏幕，未解锁/).waitFor()
        await btn('事件记录',laptop).click()
        await page.locator('dialog time').first().waitFor()
        await btn('关闭').click()
        page.once('dialog',d=>d.dismiss())
        await btn('吊销',laptop).click()
        await btn('刷新').click()
        await laptop.waitFor()
      }
      await page.close()
    }
    assert.deepEqual(errors,[])
    console.log('PASS Chrome: owner/admin separation, token, policy, control, audit, cancel revoke and layouts')
  } finally { await browser.close() }
}
run().catch(e=>{console.error(e);process.exitCode=1})
