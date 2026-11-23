import { useEffect, useState, useRef } from 'react';
import {
  listMerchantProducts, getKnowledgeDocument, bindKnowledgeDocument,
  createMerchantProduct,
  deleteMerchantProduct,
  KnowledgeDocument,
  listMerchantDocuments,
  listMerchantOrders,
  MerchantProductInput,
  updateMerchantOrderStatus,
  updateMerchantProduct,
  uploadMerchantDocument
} from '../api/merchant';
import { KnowledgeDocumentView } from '../components/KnowledgeDocumentView';
import type { Account } from '../types/auth';
import type { Order } from '../types/order';
import type { ProductDetail } from '../types/product';
import { PageSizeSelect, PaginationBar, PanelMessage, orderStatusText, totalPages } from './admin/AdminCommon';

type MerchantPageProps = {
  account: Account;
  token: string;
};

type ProductDetailField = 'attributes' | 'suitable_for' | 'not_suitable_for';

const emptyProductForm: MerchantProductInput = {
  name: '',
  brand: '',
  category_id: 'c_phone',
  image_url: '',
  price: '',
  market_price: '',
  stock_quantity: 10,
  stock_status: 'in_stock',
  tags: [],
  selling_points: [],
  recommend_reason: '',
  risk_notes: [],
  attributes: [],
  suitable_for: [],
  not_suitable_for: [],
  description: ''
};

export function MerchantPage({ account, token }: MerchantPageProps) {
  const [products, setProducts] = useState<ProductDetail[]>([]);
  const [documents, setDocuments] = useState<KnowledgeDocument[]>([]);
  const [orders, setOrders] = useState<Order[]>([]);
  const [editingProductId, setEditingProductId] = useState<string>();
  const [productForm, setProductForm] = useState<MerchantProductInput>(emptyProductForm);
  const [changedProductDetails, setChangedProductDetails] = useState<Partial<Record<ProductDetailField, boolean>>>({});
  const [documentForm, setDocumentForm] = useState({ title: '', doc_type: 'product_detail', content: '', product_id: '' });
  const [productSearch,setProductSearch]=useState('');
  const [documentSearch,setDocumentSearch]=useState('');
  const [selectedDocs,setSelectedDocs]=useState<string[]>([]);
  const [viewDocument,setViewDocument]=useState<KnowledgeDocument>();
  const [bindingTarget,setBindingTarget]=useState('');
  const [returnToUpload,setReturnToUpload]=useState(false);
  const productPanel=useRef<HTMLElement>(null),uploadPanel=useRef<HTMLElement>(null),detailPanel=useRef<HTMLElement>(null);
  useEffect(()=>{if(viewDocument)detailPanel.current?.scrollIntoView({behavior:"smooth",block:"start"});},[viewDocument]);
  const productChoices=products.filter(p=>p.name.toLowerCase().includes(productSearch.toLowerCase()));
  async function openDocument(id:string){try {setError('');setViewDocument(await getKnowledgeDocument(token,id));setBindingTarget('');}catch(e){setError(errorMessage(e));}}
  async function changeBinding(d:KnowledgeDocument,target:string){try {setError('');const next=await bindKnowledgeDocument(token,d.document_id,target,d.product_id??'');setViewDocument({...next,chunks:d.chunks});setBindingTarget('');setStatus(target?'资料关联已保存':'已解除关联；资料保留，未自动适用于其他商品');await refreshMerchantData();}catch(e){setError(errorMessage(e));}}
  function startProduct(){setReturnToUpload(true);setEditingProductId(undefined);setProductForm(emptyProductForm);setChangedProductDetails({});setSelectedDocs([]);productPanel.current?.scrollIntoView({behavior:'smooth'});}
  const [status, setStatus] = useState('');
  const [error, setError] = useState('');
  const [orderPage, setOrderPage] = useState(1);
  const [orderPageSize, setOrderPageSize] = useState(10);
  const [orderTotal, setOrderTotal] = useState(0);
  const [ordersLoading, setOrdersLoading] = useState(false);
  const [ordersError, setOrdersError] = useState('');
  const [shippingOrderId, setShippingOrderId] = useState('');

  useEffect(() => {
    void refreshMerchantData();
  }, [token, orderPage, orderPageSize]);

  async function refreshMerchantData() {
    setOrdersLoading(true);
    setOrdersError('');
    try {
      const [nextProducts, nextDocuments, nextOrders] = await Promise.all([
        listMerchantProducts(token),
        listMerchantDocuments(token),
        listMerchantOrders(token, orderPage, orderPageSize)
      ]);
      setProducts(nextProducts);
      setDocuments(nextDocuments);
      setOrders(nextOrders.items);
      setOrderTotal(nextOrders.total);
    } catch (err) {
      setOrdersError(errorMessage(err));
    } finally {
      setOrdersLoading(false);
    }
  }

  function editProduct(product: ProductDetail) {
    setEditingProductId(product.productId);
    setChangedProductDetails({});
    setProductForm({
      name: product.name,
      brand: product.brand,
      category_id: product.categoryId,
      image_url: product.imageUrl,
      price: product.price,
      market_price: product.marketPrice ?? product.price,
      stock_quantity: product.stockQuantity,
      stock_status: product.stockStatus,
      tags: product.tags,
      selling_points: product.sellingPoints,
      recommend_reason: product.recommendReason ?? '',
      risk_notes: product.riskNotes ?? [],
      attributes: product.attributes ?? [],
      suitable_for: product.suitableFor ?? [],
      not_suitable_for: product.notSuitableFor ?? [],
      description: product.description ?? ''
    });
  }

  function updateProductDetail<Field extends ProductDetailField>(field: Field, value: NonNullable<MerchantProductInput[Field]>) {
    setProductForm(current => ({ ...current, [field]: value }));
    setChangedProductDetails(current => ({ ...current, [field]: true }));
  }

  async function saveProduct() {
    setStatus('');
    setError('');
    if (!productForm.name.trim()) {
      setStatus('商品名称不能为空');
      return;
    }
    if ((!editingProductId || changedProductDetails.attributes) && productForm.attributes?.some(attribute => !attribute.key.trim() || !attribute.value.trim())) {
      setError('详细参数的名称和值不能为空；不需要的参数请删除');
      return;
    }
    try {
    const payload = {...normalizeForm(productForm),...(!editingProductId?{document_ids:selectedDocs}:{})};
    if (editingProductId) {
      for (const field of ['attributes', 'suitable_for', 'not_suitable_for'] as const) {
        if (!changedProductDetails[field]) delete payload[field];
      }
      await updateMerchantProduct(token, editingProductId, payload);
      setStatus('商品信息已更新');
    } else {
      const created=await createMerchantProduct(token, payload);
      setStatus('商品和所选资料关联已新增');
      if(returnToUpload){setDocumentForm(current=>({...current,product_id:created.productId}));setReturnToUpload(false);setProductSearch('');uploadPanel.current?.scrollIntoView({behavior:'smooth'});}
    }
    setEditingProductId(undefined);
    setProductForm(emptyProductForm);
    setChangedProductDetails({});
    setSelectedDocs([]);
    await refreshMerchantData();
    }catch(e){setError(errorMessage(e));}
  }

  async function uploadDocument() {
    setStatus('');
    setError('');
    if (!documentForm.title.trim() || !documentForm.content.trim()) {
      setStatus('资料标题和内容不能为空');
      return;
    }
    try { await uploadMerchantDocument(token, documentForm);
    setStatus('商品资料已上传并写入知识库');
    setDocumentForm({ title: '', doc_type: 'product_detail', content: '', product_id: '' });
    await refreshMerchantData();
    }catch(e){setError(errorMessage(e));}
  }

  async function removeProduct(productId: string) {
    setError('');
    await deleteMerchantProduct(token, productId);
    setStatus('商品已删除');
    await refreshMerchantData();
  }

  async function shipOrder(orderId: string) {
    setStatus('');
    setError('');
    setShippingOrderId(orderId);
    try {
      await updateMerchantOrderStatus(token, orderId, 'shipped');
      setStatus('订单已标记发货');
      await refreshMerchantData();
    } catch (err) {
      setError(errorMessage(err) || '发货失败，请确认订单已支付且属于当前商家');
    } finally {
      setShippingOrderId('');
    }
  }

  const orderPages = totalPages(orderTotal, orderPageSize);

  return (
    <section>
      <header className="page-header">
        <div>
          <h1>商家工作台</h1>
          <p>{account.display_name} 正在维护商品、知识素材和导购表现。</p>
        </div>
      </header>
      <div className="metric-grid">
        <section className="metric-card">
          <span>在售商品</span>
          <strong>{products.length}</strong>
        </section>
        <section className="metric-card">
          <span>知识素材</span>
          <strong>{documents.length}</strong>
        </section>
        <section className="metric-card">
          <span>订单</span>
          <strong>{orders.length}</strong>
        </section>
      </div>
      {status ? <p className="notice">{status}</p> : null}
      {error ? <p className="form-error">{error}</p> : null}
      <div className="merchant-grid">
        <section className="panel" ref={productPanel}>
          <h2>{editingProductId ? '编辑商品' : '新增商品'}</h2>
          <div className="form-grid">
            <label>
              商品名称
              <input value={productForm.name} onChange={(event) => setProductForm({ ...productForm, name: event.target.value })} />
            </label>
            <label>
              品牌
              <input value={productForm.brand} onChange={(event) => setProductForm({ ...productForm, brand: event.target.value })} />
            </label>
            <label>
              类目
              <select value={productForm.category_id} onChange={(event) => setProductForm({ ...productForm, category_id: event.target.value })}>
                <option value="c_phone">手机</option>
                <option value="c_mouse">鼠标</option>
              </select>
            </label>
            <label>
              价格
              <input value={productForm.price} onChange={(event) => setProductForm({ ...productForm, price: event.target.value })} />
            </label>
            <label>
              市场价
              <input value={productForm.market_price} onChange={(event) => setProductForm({ ...productForm, market_price: event.target.value })} />
            </label>
            <label>
              库存
              <input
                type="number"
                value={productForm.stock_quantity}
                onChange={(event) => setProductForm({ ...productForm, stock_quantity: Number(event.target.value) })}
              />
            </label>
            <label className="form-span">
              图片 URL
              <input value={productForm.image_url} onChange={(event) => setProductForm({ ...productForm, image_url: event.target.value })} />
            </label>
            <label className="form-span">
              标签
              <input value={productForm.tags.join('，')} onChange={(event) => setProductForm({ ...productForm, tags: splitWords(event.target.value) })} />
            </label>
            <label className="form-span">
              卖点
              <input
                value={productForm.selling_points.join('，')}
                onChange={(event) => setProductForm({ ...productForm, selling_points: splitWords(event.target.value) })}
              />
            </label>
            <label className="form-span">
              推荐理由
              <textarea value={productForm.recommend_reason} onChange={(event) => setProductForm({ ...productForm, recommend_reason: event.target.value })} />
            </label>
            <label className="form-span">
              商品描述
              <textarea value={productForm.description} onChange={(event) => setProductForm({ ...productForm, description: event.target.value })} />
            </label>
            <fieldset className="form-span">
              <legend>详细参数（可选）</legend>
              {(productForm.attributes ?? []).map((attribute, index) => (
                <div className="form-grid" key={index}>
                  <label>
                    参数名称
                    <input aria-label={`参数名称 ${index + 1}`} value={attribute.key} onChange={event => updateProductDetail('attributes', (productForm.attributes ?? []).map((item, i) => i === index ? { ...item, key: event.target.value } : item))} />
                  </label>
                  <label>
                    参数值
                    <input aria-label={`参数值 ${index + 1}`} value={attribute.value} onChange={event => updateProductDetail('attributes', (productForm.attributes ?? []).map((item, i) => i === index ? { ...item, value: event.target.value } : item))} />
                  </label>
                  <label>
                    单位（可选）
                    <input aria-label={`参数单位 ${index + 1}`} value={attribute.unit ?? ''} onChange={event => updateProductDetail('attributes', (productForm.attributes ?? []).map((item, i) => i === index ? { ...item, unit: event.target.value } : item))} />
                  </label>
                  <button className="button button--ghost" aria-label={`删除参数 ${index + 1}`} onClick={() => updateProductDetail('attributes', (productForm.attributes ?? []).filter((_, i) => i !== index))}>删除参数</button>
                </div>
              ))}
              <button className="button button--ghost" onClick={() => updateProductDetail('attributes', [...(productForm.attributes ?? []), { key: '', value: '', unit: '' }])}>新增参数</button>
            </fieldset>
            <label className="form-span">
              适用人群（逗号分隔，可选）
              <input value={(productForm.suitable_for ?? []).join('，')} onChange={event => updateProductDetail('suitable_for', event.target.value.split(/[，,]/))} />
            </label>
            <label className="form-span">
              不适用人群（逗号分隔，可选）
              <input value={(productForm.not_suitable_for ?? []).join('，')} onChange={event => updateProductDetail('not_suitable_for', event.target.value.split(/[，,]/))} />
            </label>
          </div>
          {!editingProductId && <fieldset><legend>关联已有资料（可选）</legend>
            <input aria-label="查找未绑定资料" placeholder="按资料标题查找" value={documentSearch} onChange={e=>setDocumentSearch(e.target.value)} />
            {documents.filter(d=>!d.product_id&&d.title.includes(documentSearch)).map(d=><label key={d.document_id}><input type="checkbox" checked={selectedDocs.includes(d.document_id)} onChange={e=>setSelectedDocs(current=>e.target.checked?[...current,d.document_id]:current.filter(id=>id!==d.document_id))}/>{d.title}</label>)}
            <p>仅可选择本商家未绑定资料；可先保存商品，再上传新资料。</p>
          </fieldset>}
          {editingProductId && <div><p>已关联资料</p>{documents.filter(d=>d.product_id===editingProductId).map(d=><button className="button button--ghost" key={d.document_id} onClick={()=>void openDocument(d.document_id)}>{d.title}（查看 / 解除关联）</button>)}<p>绑定已有未关联资料：点击下方“已上传资料”的标题操作。</p></div>}
          <div className="panel-actions">
            {editingProductId ? (
              <button
                className="button button--ghost"
                onClick={() => {
                  setEditingProductId(undefined);
                  setProductForm(emptyProductForm);
                  setChangedProductDetails({});
                }}
              >
                取消编辑
              </button>
            ) : null}
            <button className="button" onClick={saveProduct}>
              保存商品
            </button>
          </div>
        </section>
        <section className="panel" ref={uploadPanel}>
          <h2>上传商品资料</h2>
          <div className="form-grid form-grid--single">
            <label>
              标题
              <input value={documentForm.title} onChange={(event) => setDocumentForm({ ...documentForm, title: event.target.value })} />
            </label>
            <label>
              类型
              <select value={documentForm.doc_type} onChange={(event) => setDocumentForm({ ...documentForm, doc_type: event.target.value })}>
                <option value="product_detail">商品详情</option>
                <option value="promotion">营销规则</option>
                <option value="after_sale">售后政策</option>
              </select>
            </label>
            <label>关联商品（可选）
              <input aria-label="查找关联商品" placeholder="按商品名称查找" value={productSearch} onChange={e=>setProductSearch(e.target.value)} />
              <select aria-label="上传资料关联商品" value={documentForm.product_id} onChange={e=>setDocumentForm({...documentForm,product_id:e.target.value})}>
                <option value="">不关联商品（独立资料）</option>
                {products.filter(p=>productChoices.includes(p)||p.productId===documentForm.product_id).map(p=><option key={p.productId} value={p.productId}>{p.name} · {p.productId}</option>)}
              </select>
            </label>
            <p>未绑定不代表适用于所有商品。{!products.length?'当前没有商品。':''}<button className="button button--ghost" onClick={startProduct}>先新增商品</button>保存商品后自动返回；已填写资料内容会保留。</p>
            <label>
              内容
              <textarea value={documentForm.content} onChange={(event) => setDocumentForm({ ...documentForm, content: event.target.value })} />
            </label>
          </div>
          <div className="panel-actions">
            <button className="button" onClick={uploadDocument}>
              上传资料
            </button>
          </div>
        </section>
      </div>
      <section className="panel">
        <h2>商品运营</h2>
        <table className="data-table">
          <thead>
            <tr>
              <th>商品</th>
              <th>价格</th>
              <th>库存</th>
              <th>导购卖点</th><th>关联资料</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {products.map((product) => (
              <tr key={product.productId}>
                <td>{product.name}</td>
                <td>¥{product.price}</td>
                <td>{product.stockStatus}</td>
                <td>{product.sellingPoints.join(' / ')}</td><td>{documents.filter(d=>d.product_id===product.productId).map(d=><button className="button button--ghost" key={d.document_id} onClick={()=>void openDocument(d.document_id)}>{d.title}</button>)}<button className="button button--ghost" onClick={()=>{setDocumentForm(current=>({...current,product_id:product.productId}));setProductSearch('');uploadPanel.current?.scrollIntoView({behavior:'smooth'});}}>上传并关联资料</button></td>
                <td>
                  <button className="button button--ghost" onClick={() => editProduct(product)}>
                    编辑
                  </button>
                  <button className="button button--ghost" onClick={() => removeProduct(product.productId)}>
                    删除
                  </button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
      <section className="panel">
        <div className="panel-title-row">
          <div>
            <h2>订单履约</h2>
            <p>共 {orderTotal} 个订单，第 {orderPage} / {orderPages} 页。只有已支付的待发货订单可以发货。</p>
          </div>
          <PageSizeSelect
            value={orderPageSize}
            onChange={(value) => {
              setOrderPageSize(value);
              setOrderPage(1);
            }}
          />
        </div>
        <table className="data-table">
          <thead>
            <tr>
              <th>订单</th>
              <th>状态</th>
              <th>金额</th>
              <th>商品</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {orders.map((order) => (
              <tr key={order.order_id}>
                <td>{order.order_id}</td>
                <td>{orderStatusText(order.status)}</td>
                <td>¥{order.total_amount}</td>
                <td>{order.items.map((item) => `${item.name} x${item.quantity}`).join('，')}</td>
                <td>
                  {order.status === 'pending_ship' ? (
                    <button
                      className="button button--ghost"
                      disabled={shippingOrderId === order.order_id}
                      onClick={() => shipOrder(order.order_id)}
                    >
                      {shippingOrderId === order.order_id ? '发货中...' : '发货'}
                    </button>
                  ) : (
                    <span className="muted-text">{merchantOrderActionHint(order.status)}</span>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        <PanelMessage loading={ordersLoading} error={ordersError} empty={!orders.length ? '暂无订单' : ''} />
        <PaginationBar
          loading={ordersLoading}
          page={orderPage}
          totalPages={orderPages}
          visibleCount={orders.length}
          total={orderTotal}
          onPrev={() => setOrderPage((current) => Math.max(1, current - 1))}
          onNext={() => setOrderPage((current) => Math.min(orderPages, current + 1))}
        />
      </section>
      {viewDocument && <section className="panel" aria-label="资料详情" ref={detailPanel}>
        <KnowledgeDocumentView document={viewDocument} onClose={()=>setViewDocument(undefined)}/>
        {viewDocument.product_id ? <button className="button" onClick={()=>void changeBinding(viewDocument,'')}>解除关联</button> : <div>
          <input aria-label="详情查找商品" placeholder="按商品名称查找" value={productSearch} onChange={e=>setProductSearch(e.target.value)}/>
          <select aria-label="详情关联商品" value={bindingTarget} onChange={e=>setBindingTarget(e.target.value)}><option value="">选择本商家商品</option>{productChoices.map(p=><option key={p.productId} value={p.productId}>{p.name}</option>)}</select>
          <button className="button" disabled={!bindingTarget} onClick={()=>void changeBinding(viewDocument,bindingTarget)}>绑定商品</button>
        </div>}
      </section>}
      <section className="panel">
        <h2>已上传资料</h2>
        <table className="data-table">
          <thead>
            <tr>
              <th>标题</th>
              <th>类型</th>
              <th>状态</th>
              <th>Chunk</th><th>关联商品</th>
            </tr>
          </thead>
          <tbody>
            {documents.map((document) => (
              <tr key={document.document_id}>
                <td><button className="button button--ghost" onClick={()=>void openDocument(document.document_id)}>{document.title}</button></td>
                <td>{document.doc_type}</td>
                <td>{document.status}</td>
                <td>{document.chunk_count}</td><td>{document.product_id ? `${document.product_name || document.product_id}（${document.product_status}）` : "未关联"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
    </section>
  );
}

function splitWords(value: string) {
  return value
    .split(/[，,]/)
    .map((item) => item.trim())
    .filter(Boolean);
}

function merchantOrderActionHint(status: Order['status']) {
  if (status === 'pending_payment') return '待用户支付';
  if (status === 'shipped') return '已发货';
  if (status === 'completed') return '已完成';
  if (status === 'closed_timeout') return '支付超时关闭';
  if (status === 'refund_requested') return '退款处理中';
  if (status === 'refunded') return '已退款';
  return '不可发货';
}

function errorMessage(err: unknown) {
  if (err instanceof Error) return err.message;
  return '操作失败';
}

function normalizeForm(input: MerchantProductInput): MerchantProductInput {
  return {
    ...input,
    suitable_for: input.suitable_for?.map(value => value.trim()).filter(Boolean),
    not_suitable_for: input.not_suitable_for?.map(value => value.trim()).filter(Boolean),
    brand: input.brand || '未设置',
    price: input.price || '0.00',
    market_price: input.market_price || input.price || '0.00',
    image_url: input.image_url || 'https://images.unsplash.com/photo-1516321318423-f06f85e504b3?auto=format&fit=crop&w=640&q=80',
    recommend_reason: input.recommend_reason || input.description,
    description: input.description || input.recommend_reason
  };
}
