import { useContext, useEffect, useId, useRef, type ReactNode } from 'react'
import { X } from 'lucide-react'
import { PageActivityContext } from '@/lib/page-cache-hooks'
import { useI18n } from '@/lib/i18n-context'

export default function PayCoreDialog({ title, children, busy, close }: {
  title: string; children: ReactNode; busy: boolean; close: () => void
}) {
  const ref = useRef<HTMLDialogElement>(null)
  const id = useId()
  const active = useContext(PageActivityContext)
  const zh = useI18n().language === 'zh-CN'
  useEffect(() => {
    const dialog = ref.current
    if (!active || !dialog) return
    dialog.showModal()
    return () => dialog.close()
  }, [active])
  return <dialog ref={ref} className="paycore-dialog" aria-labelledby={id} onCancel={event => { event.preventDefault(); if (!busy) close() }}>
    <header><h3 id={id}>{title}</h3><button className="round-tool" type="button" disabled={busy} onClick={close} aria-label={zh ? '关闭' : 'Close'}><X size={16} /></button></header>
    {children}
  </dialog>
}
