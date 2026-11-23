import type { ProductAttribute, ProductDetail } from '../types/product';
import type { Order } from '../types/order';
import { requestJSON } from './http';

export type MerchantProductInput = {
  attributes?: ProductAttribute[];
  suitable_for?: string[];
  not_suitable_for?: string[];
  document_ids?: string[];
  name: string;
  brand: string;
  category_id: string;
  image_url: string;
  price: string;
  market_price: string;
  stock_quantity: number;
  stock_status: string;
  tags: string[];
  selling_points: string[];
  recommend_reason: string;
  risk_notes: string[];
  description: string;
};

export type KnowledgeDocument = {
 product_id?: string; product_name?: string; product_status?: string; content?: string; content_hash?: string;
 chunks?: { chunkId: string; chunk_index: number; content: string; content_origin?: string }[];
  document_id: string;
  merchant_id: string;
  title: string;
  doc_type: string;
  status: string;
  chunk_count: number;
  created_at: string;
};

export type PagedResponse<T> = {
  items: T[];
  page: number;
  page_size: number;
  total: number;
};

export async function createMerchantProduct(token: string, input: MerchantProductInput): Promise<ProductDetail> {
  return requestJSON<ProductDetail>('/merchant/products', {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify(input)
  });
}

export async function updateMerchantProduct(token: string, productId: string, input: MerchantProductInput): Promise<ProductDetail> {
  return requestJSON<ProductDetail>(`/merchant/products/${productId}`, {
    method: 'PATCH',
    headers: authHeaders(token),
    body: JSON.stringify(input)
  });
}

export async function deleteMerchantProduct(token: string, productId: string): Promise<void> {
  await requestJSON(`/merchant/products/${productId}`, {
    method: 'DELETE',
    headers: authHeaders(token)
  });
}

export async function listMerchantOrders(token: string, page = 1, pageSize = 10): Promise<PagedResponse<Order>> {
  return requestJSON<PagedResponse<Order>>(`/merchant/orders?page=${page}&page_size=${pageSize}`, {
    headers: authHeaders(token)
  });
}

export async function updateMerchantOrderStatus(token: string, orderId: string, status: Order['status']): Promise<Order> {
  return requestJSON<Order>(`/merchant/orders/${orderId}`, {
    method: 'PATCH',
    headers: authHeaders(token),
    body: JSON.stringify({ status })
  });
}

export async function listMerchantDocuments(token: string): Promise<KnowledgeDocument[]> {
  const items: KnowledgeDocument[]=[];
  for(let page=1;;page++) {const data=await requestJSON<PagedResponse<KnowledgeDocument>>(`/merchant/documents?page=${page}&page_size=100`,{headers:authHeaders(token)});items.push(...data.items);if(page*data.page_size>=data.total)break;}return items;
}

export async function uploadMerchantDocument(
  token: string,
  input: { title: string; doc_type: string; content: string; product_id?: string }
): Promise<KnowledgeDocument> {
  return requestJSON<KnowledgeDocument>('/merchant/documents', {
    method: 'POST',
    headers: authHeaders(token),
    body: JSON.stringify(input)
  });
}

function authHeaders(token: string) {
  return {
    Authorization: `Bearer ${token}`
  };
}

export async function listMerchantProducts(token:string, keyword=''):Promise<ProductDetail[]> {
 const data=await requestJSON<{items:ProductDetail[]}>(`/merchant/products?keyword=${encodeURIComponent(keyword)}`,{headers:authHeaders(token)});return data.items;
}
export async function getKnowledgeDocument(token:string,id:string,admin=false):Promise<KnowledgeDocument> {
 return requestJSON(`/${admin?'admin':'merchant'}/documents/${encodeURIComponent(id)}`,{headers:authHeaders(token)});
}
export async function bindKnowledgeDocument(token:string,id:string,productId:string,expected:string):Promise<KnowledgeDocument> {
 return requestJSON(`/merchant/documents/${encodeURIComponent(id)}/product`,{method:'PATCH',headers:authHeaders(token),body:JSON.stringify({product_id:productId,expected_product_id:expected})});
}
