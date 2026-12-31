import type { App } from 'vue'
import { Alert, Button, ConfigProvider, Form, Input } from 'ant-design-vue'

// 登录和面板共用的最小组件集；其他组件在进入受保护路由时再安装。
export default function installLoginComponents(app: App) {
  app.use(ConfigProvider).use(Alert).use(Button).use(Form).use(Input)
}
