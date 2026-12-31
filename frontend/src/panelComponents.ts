import type { App } from 'vue'
import {
  AutoComplete, Badge, Breadcrumb, Card, Checkbox, Col, Collapse, Descriptions, Divider,
  Drawer, Dropdown, Empty, InputNumber, Layout, List, Menu, Modal, Popconfirm, Popover, Progress,
  Radio, Result, Row, Select, Space, Spin, Steps, Switch, Table, Tabs, Tag, Tooltip, Tree, Typography, Upload,
} from 'ant-design-vue'

// 登录页不依赖后台的表格、树、弹窗等。组件族通过 install 一并注册子组件。
export default function installPanelComponents(app: App) {
  for (const component of [
    AutoComplete, Badge, Breadcrumb, Card, Checkbox, Col, Collapse, Descriptions, Divider,
    Drawer, Dropdown, Empty, InputNumber, Layout, List, Menu, Modal, Popconfirm, Popover, Progress,
    Radio, Result, Row, Select, Space, Spin, Steps, Switch, Table, Tabs, Tag, Tooltip, Tree, Typography, Upload,
  ]) app.use(component)
}
