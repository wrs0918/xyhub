import * as React from 'react'
import { useNavigate, useParams, useSearchParams } from 'react-router-dom'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { SuppliersTab, type CatalogItem } from './SuppliersTab'
import { RulesTab, type RulePrefill } from './RulesTab'
import { StockTab } from './StockTab'
import { WatchdogTab } from './WatchdogTab'
import type { SupplierRecord } from '@/types/index'

type DeliveryTabKey = 'rules' | 'stock' | 'suppliers' | 'watchdog'

const VALID_TABS: DeliveryTabKey[] = ['rules', 'stock', 'suppliers', 'watchdog']

const TAB_ITEMS: Array<{ key: DeliveryTabKey; label: string }> = [
  { key: 'rules', label: '发货规则' },
  { key: 'stock', label: '卡密库存' },
  { key: 'suppliers', label: '自动货源' },
  { key: 'watchdog', label: '缺货保护' },
]

function normalizeTab(raw?: string | null): DeliveryTabKey {
  if (raw && (VALID_TABS as string[]).includes(raw)) {
    return raw as DeliveryTabKey
  }
  return 'rules'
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
    <div className="space-y-4">
      <h1 className="sr-only">自动发货</h1>

      <Tabs value={activeTab} onValueChange={handleTabChange} className="space-y-4">
        <TabsList className="flex h-auto min-h-10 w-full flex-wrap items-center justify-start gap-6 rounded-none border-b border-border bg-transparent p-0">
          {TAB_ITEMS.map((item) => (
            <TabsTrigger
              key={item.key}
              value={item.key}
              className="relative -mb-px min-h-10 rounded-none border-0 border-b-2 border-transparent px-0.5 py-2.5 text-sm font-medium text-muted-foreground transition-colors hover:text-foreground data-[state=active]:border-primary data-[state=active]:bg-transparent data-[state=active]:font-semibold data-[state=active]:text-primary data-[state=active]:shadow-none dark:data-[state=active]:border-blue-400 dark:data-[state=active]:text-blue-300"
            >
              {item.label}
            </TabsTrigger>
          ))}
        </TabsList>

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

        <TabsContent value="suppliers">
          <SuppliersTab onQuickCreateRule={handleQuickCreateRule} />
        </TabsContent>

        <TabsContent value="watchdog">
          <WatchdogTab />
        </TabsContent>
      </Tabs>
    </div>
  )
}
