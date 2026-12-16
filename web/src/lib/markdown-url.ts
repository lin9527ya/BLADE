// Markdown 图片/链接源策略：目标内容（漏洞描述、报告、打法卡片）里可以嵌入
// `![x](https://attacker/beacon)`。操作员打开页面时浏览器会自动加载远程图片，
// 向蜜罐回连暴露访问者 IP / 确认有人查看。默认不自动加载外部图片：只允许
// 同源相对路径、/api/ 截图与 data:image/*（光栅）/ blob:；外部 http(s) 图片
// 只渲染成需点击的链接（不自动发请求）。
export type MarkdownImageDecision =
  | { kind: "load"; src: string; external: false }
  | { kind: "external"; src: string; external: true }
  | { kind: "blocked"; reason: string };

const SAFE_DATA_IMAGE = /^data:image\/(?:png|jpe?g|gif|webp|avif|bmp);/i;

export function markdownImagePolicy(raw: string | undefined | null): MarkdownImageDecision {
  const src = (raw ?? "").trim();
  if (!src) return { kind: "blocked", reason: "空图片地址" };
  // 协议相对 //evil 视为外部 http(s)，不可自动加载。
  if (src.startsWith("//")) return { kind: "external", src, external: true };
  if (src.startsWith("/") || src.startsWith("./") || src.startsWith("../")) {
    return { kind: "load", src, external: false };
  }
  if (/^https?:\/\//i.test(src)) return { kind: "external", src, external: true };
  if (/^blob:/i.test(src)) return { kind: "load", src, external: false };
  if (SAFE_DATA_IMAGE.test(src)) return { kind: "load", src, external: false };
  return { kind: "blocked", reason: "不支持的图片地址协议" };
}
