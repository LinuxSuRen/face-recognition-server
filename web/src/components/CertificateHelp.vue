<script setup>
defineProps({fingerprint: {type: String, required: true}})
</script>

<template>
  <details class="certificate-help">
    <summary>如何让手机或电脑信任本地证书？</summary>
    <p>安装根证书会扩大整台设备的信任范围。仅在你信任服务器管理员时安装，并通过另一条可信渠道核对 SHA-256 指纹，不能只相信此页面。</p>
    <code>{{ fingerprint }}</code>
    <a href="/api/v1/auth/https/ca.crt" download="face-server-ca.crt">下载公开根证书</a>
    <ul>
      <li>iPhone / iPad：用 Safari 下载，在「设置 → 通用 → VPN 与设备管理」安装描述文件，再到「通用 → 关于本机 → 证书信任设置」开启完全信任。</li>
      <li>Android：在系统设置中搜索「安装证书」，选择「CA 证书」并打开下载的文件。部分应用不采用系统的用户证书，请使用浏览器访问。</li>
      <li>电脑：将证书导入系统或浏览器的受信任根证书库。</li>
    </ul>
    <p>重新打开 HTTPS 地址，确认没有安全警告，再授予摄像头权限。停止使用时请移除该根证书。</p>
  </details>
</template>

<style scoped>
.certificate-help { min-width: 0; overflow-wrap: anywhere; font-size: 14px; line-height: 1.6; color: var(--muted); }
summary, a { cursor: pointer; color: var(--primary); padding: 10px 0; }
code, a { display: block; }
ul { padding-left: 20px; }
p, ul { margin: 6px 0; }
</style>
