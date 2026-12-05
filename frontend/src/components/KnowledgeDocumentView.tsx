import type { KnowledgeDocument } from '../api/merchant';
export function KnowledgeDocumentView({document:d,onClose}:{document:KnowledgeDocument;onClose:()=>void}) {
 return <div style={{overflowWrap:"anywhere"}}><div className="panel-title-row"><h2>{d.title}</h2><button className="button button--ghost" onClick={onClose}>关闭详情</button></div>
 <p>资料 ID：{d.document_id} · {d.doc_type} · {d.status} · {d.chunk_count} 个片段</p>
 <p>关联商品：{d.product_id ? `${d.product_name || d.product_id}（${d.product_id} / ${d.product_status}）` : '未关联（不代表适用于所有商品）'}</p>
 <p>正文哈希：{d.content_hash || '旧资料未登记'}</p><h3>资料完整正文</h3>
 <pre style={{whiteSpace:'pre-wrap',overflowWrap:'anywhere',maxHeight:'32rem',overflow:'auto'}}>{d.content || '资料正文为空；未宣称恢复全文。'}</pre>
 <details><summary>查看实际保存的片段（{d.chunks?.length??0}）</summary>{d.chunks?.map(c=><div key={c.chunkId}><p>{c.chunkId} · 顺序 {c.chunk_index} · {c.content_origin}</p><pre style={{whiteSpace:'pre-wrap',overflowWrap:'anywhere'}}>{c.content}</pre></div>)}</details></div>;
}
