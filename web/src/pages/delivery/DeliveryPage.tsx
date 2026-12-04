import * as React from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { Activity, Database, Truck, Waypoints } from 'lucide-react'
import { PageHeader } from '@/components/common/PageHeader'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { SuppliersTab, type CatalogItem } from './SuppliersTab'
import { RulesTab, type RulePrefill } from './RulesTab'
import { StockTab } from './StockTab'
import { WatchdogTab } from './WatchdogTab'
import type { SupplierRecord } from '@/types/index'

type DeliveryTabKey = 'suppliers' | 'rules' | 'stock' | 'watchdog'

const VALID_TABS: DeliveryTabKey[] = ['suppliers', 'rules', 'stock', 'watchdog']

function normalizeTab(raw?: string | null): DeliveryTabKey {
  if (raw && (VALID_TABS as string[]).includes(raw)) {
    return raw as DeliveryTabKey
  }
  return 'suppliers'
}

export function DeliveryPage() {
  const { tab: paramTab } = useParams<{ tab?: string }>()
  const [searchParams, setSearchParams] = useSearchParams()
  const navigate = useNavigate()

  const activeTab = normalizeTab(paramTab || searchParams.get('tab'))
  const [rulePrefill, setRulePrefill] = React.useState<RulePrefill | null>(null)
  const [stockProductId, setStockProductId] = React.useState<number | null>(null)

  const handleTabChange = (next: string) => {
    const key = normalizeTab(next)
    if (paramTab) {
      navigate(`/delivery/${key}`, { replace: true })
    } else {
      const nextParams = new URLSearchParams(searchParams)
      nextParams.set('tab', key)
      setSearchParams(nextParams, { replace: true })
    }
  }

  const handleQuickCreateRule = (supplier: SupplierRecord, item: CatalogItem) => {
    setRulePrefill({ supplier, item })
    handleTabChange('rules')
  }

  const handleOpenStock = (productId: number) => {
    setStockProductId(productId)
    handleTabChange('stock')
  }

  return (
    <div className="space-y-6">
      <PageHeader
        title="货源与自动履约"
        description="统一管理上游货源 API、自动发货规则、本地卡密库及上游库存与成本倒挂巡检。"
      />

      <Tabs value={activeTab} onValueChange={handleTabChange} className="space-y-4">
        <TabsList className="grid w-full max-w-xl grid-cols-4">
          <TabsTrigger value="suppliers" className="gap-1.5">
            <Waypoints className="size-3.5" />
            <span>货源</span>
          </TabsTrigger>
          <TabsTrigger value="rules" className="gap-1.5">
            <Truck className="size-3.5" />
            <span>发货规则</span>
          </TabsTrigger>
          <TabsTrigger value="stock" className="gap-1.5">
            <Database className="size-3.5" />
            <span>卡密库存</span>
          </TabsTrigger>
          <TabsTrigger value="watchdog" className="gap-1.5">
            <Activity className="size-3.5" />
            <span>上游巡检</span>
          </TabsTrigger>
        </TabsList>

        <TabsContent value="suppliers">
          <SuppliersTab onQuickCreateRule={handleQuickCreateRule} />
        </TabsContent>

        <TabsContent value="rules">
          <RulesTab
            prefill={rulePrefill}
            onPrefillConsumed={() => setRulePrefill(null)}
            onOpenStock={handleOpenStock}
          />
        </TabsContent>

        <TabsContent value="stock">
          <StockTab initialProductId={stockProductId} />
        </TabsContent>

        <TabsContent value="watchdog">
          <WatchdogTab />
        </TabsContent>
      </Tabs>
    </div>
  )
}
