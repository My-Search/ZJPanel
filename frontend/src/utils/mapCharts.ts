// 仅注册地图现有系列；时间走势所需的网格、折线在独立入口中加载。
import { use } from 'echarts/core'
import { CustomChart, EffectScatterChart, LinesChart, ScatterChart } from 'echarts/charts'
import { GeoComponent, TooltipComponent } from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'

use([CanvasRenderer, GeoComponent, TooltipComponent, CustomChart, EffectScatterChart, LinesChart, ScatterChart])
export { init, registerMap } from 'echarts/core'
