// UI — Offline-First Shopee/Foodpanda Product Artwork & Category Icons
// Renders crisp, instant-loading SVG product cards for all 24 starter SKUs plus
// smart keyword/category matching for custom products (zero external CDN requests).

const ART_CACHE = new Map();

function svgToDataUrl(svg) {
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg.replace(/\s+/g, " ").trim())}`;
}

function wrapCard(bg1, bg2, badgeText, innerSvg) {
  return svgToDataUrl(`
    <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 220">
      <defs>
        <linearGradient id="bg" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0%" stop-color="${bg1}"/>
          <stop offset="100%" stop-color="${bg2}"/>
        </linearGradient>
        <radialGradient id="glow" cx="50%" cy="46%" r="48%">
          <stop offset="0%" stop-color="#ffffff" stop-opacity="0.78"/>
          <stop offset="100%" stop-color="#ffffff" stop-opacity="0"/>
        </radialGradient>
      </defs>
      <rect width="320" height="220" fill="url(#bg)"/>
      <circle cx="160" cy="108" r="96" fill="url(#glow)"/>
      <ellipse cx="160" cy="184" rx="82" ry="12" fill="#183024" opacity="0.10"/>
      ${innerSvg}
      ${badgeText ? `<text x="160" y="206" text-anchor="middle" font-family="system-ui,-apple-system,sans-serif" font-size="12" font-weight="700" fill="#264638" opacity="0.58">${badgeText}</text>` : ""}
    </svg>
  `);
}

const SKU_ART = {
  "VEG-TOM": () => wrapCard("#FFF1EE", "#FFDAD1", "FRESH PRODUCE", `
    <circle cx="122" cy="126" r="42" fill="#E6392E"/>
    <ellipse cx="108" cy="110" rx="11" ry="7" transform="rotate(-25 108 110)" fill="#FF8C82" opacity="0.65"/>
    <path d="M122 82 C115 70 105 74 114 86 C104 83 102 92 115 91 C122 98 128 96 128 90 C140 93 142 82 130 85 C135 73 125 70 122 82 Z" fill="#2F7D4C"/>
    <circle cx="192" cy="134" r="44" fill="#D62828"/>
    <ellipse cx="176" cy="117" rx="12" ry="8" transform="rotate(-25 176 117)" fill="#FF928A" opacity="0.6"/>
    <path d="M192 88 C186 76 176 80 184 92 C174 89 172 98 185 97 C192 104 198 102 198 96 C210 99 212 88 200 91 C205 79 195 76 192 88 Z" fill="#236B3F"/>
  `),
  "VEG-ONI": () => wrapCard("#FDF0F6", "#F3D3E6", "FARM SHALLOTS", `
    <path d="M125 70 C125 90 92 104 92 136 C92 162 112 174 132 174 C152 174 172 162 172 136 C172 104 139 90 139 70 Z" fill="#A62B66"/>
    <path d="M132 76 C122 104 114 136 122 168" stroke="#D96B9F" stroke-width="3" fill="none" opacity="0.65"/>
    <path d="M190 78 C190 96 160 110 160 140 C160 164 178 176 196 176 C214 176 232 164 232 140 C232 110 202 96 202 78 Z" fill="#8C1D53"/>
    <path d="M196 84 C188 110 182 138 188 170" stroke="#CC568F" stroke-width="3" fill="none" opacity="0.6"/>
    <path d="M132 70 C130 56 122 50 118 46 M196 78 C198 64 206 56 212 52" stroke="#5B8C45" stroke-width="5" stroke-linecap="round"/>
  `),
  "VEG-GAR": () => wrapCard("#FAF7F0", "#EFE7D6", "NATIVE GARLIC", `
    <path d="M154 64 L166 64 L164 88 C196 92 216 116 216 144 C216 166 194 176 160 176 C126 176 104 166 104 144 C104 116 124 92 156 88 Z" fill="#F8F4EA" stroke="#D5C8B0" stroke-width="3"/>
    <path d="M160 88 C144 112 138 144 142 174 M160 88 C176 112 182 144 178 174 M160 88 L160 175" stroke="#DFD2BC" stroke-width="2.5" fill="none"/>
    <ellipse cx="140" cy="134" rx="14" ry="28" fill="#FFFFFF" opacity="0.65"/>
  `),
  "VEG-CAB": () => wrapCard("#ECF9F0", "#CFEFD9", "HIGHLAND GREENS", `
    <circle cx="160" cy="124" r="56" fill="#4BA865"/>
    <circle cx="160" cy="126" r="46" fill="#6CC782"/>
    <circle cx="160" cy="128" r="35" fill="#93DF9F"/>
    <path d="M126 98 C146 112 148 140 132 162 M194 98 C174 112 172 140 188 162 M160 74 C156 106 164 134 160 172" stroke="#E5FAEA" stroke-width="4" fill="none" stroke-linecap="round"/>
  `),
  "VEG-SQU": () => wrapCard("#FFF6E6", "#FCE0B2", "KALABASA", `
    <ellipse cx="122" cy="134" rx="34" ry="44" fill="#D97716"/>
    <ellipse cx="198" cy="134" rx="34" ry="44" fill="#D97716"/>
    <ellipse cx="160" cy="134" rx="44" ry="48" fill="#F29422"/>
    <ellipse cx="160" cy="134" rx="22" ry="47" fill="#FAAB3C"/>
    <path d="M152 86 C152 68 164 60 176 62 C172 72 168 78 168 88 Z" fill="#3D7A44"/>
  `),
  "VEG-CRN": () => wrapCard("#FFFBE6", "#FCEEA7", "SWEET CORN", `
    <g transform="rotate(-14 140 124)">
      <ellipse cx="140" cy="120" rx="26" ry="58" fill="#F5C324"/>
      <path d="M122 86 H158 M118 102 H162 M116 118 H164 M118 134 H162 M122 150 H158" stroke="#D99B08" stroke-width="3" stroke-dasharray="6 5"/>
      <path d="M114 132 C104 166 122 184 140 184 C158 184 176 166 166 132 C154 152 148 160 140 162 C132 160 126 152 114 132 Z" fill="#469952"/>
    </g>
    <g transform="rotate(14 188 128)">
      <ellipse cx="188" cy="124" rx="24" ry="54" fill="#FACC2E"/>
      <path d="M172 92 H204 M168 108 H208 M168 124 H208 M172 140 H204" stroke="#D99B08" stroke-width="3" stroke-dasharray="6 5"/>
      <path d="M164 136 C156 168 172 184 188 184 C204 184 220 168 212 136 C200 154 194 162 188 164 C182 162 176 154 164 136 Z" fill="#357D40"/>
    </g>
  `),
  "FRT-MNG": () => wrapCard("#FFF9E0", "#FFE58F", "SWEET CARABAO", `
    <path d="M110 132 C104 92 142 66 186 74 C216 80 226 108 212 138 C198 168 162 180 132 172 C116 167 112 152 110 132 Z" fill="#F7B500"/>
    <path d="M126 124 C126 98 152 82 182 86 C198 88 206 102 198 120 C188 142 154 148 134 140 Z" fill="#FFD84D" opacity="0.8"/>
    <path d="M188 74 C198 56 220 56 228 66 C216 74 202 78 188 74 Z" fill="#2F8546"/>
  `),
  "FRT-BAN": () => wrapCard("#FFFCE6", "#FAF0B1", "LAKATAN", `
    <path d="M98 150 C138 176 196 156 218 92 C222 82 212 74 204 82 C182 128 138 144 102 136 C92 134 90 144 98 150 Z" fill="#F4C419"/>
    <path d="M112 162 C154 184 208 162 228 102 C232 92 222 86 214 94 C194 138 152 154 116 148 C106 146 104 156 112 162 Z" fill="#FFD93D"/>
    <rect x="206" y="72" width="16" height="12" rx="4" transform="rotate(24 214 78)" fill="#6D4C2B"/>
  `),
  "FRT-CAL": () => wrapCard("#ECFAEE", "#C9F0CE", "FRESH CITRUS", `
    <circle cx="128" cy="134" r="34" fill="#378E45"/>
    <circle cx="192" cy="136" r="34" fill="#2D7D3A"/>
    <circle cx="160" cy="112" r="36" fill="#49A856"/>
    <circle cx="160" cy="112" r="24" fill="#F7C948" opacity="0.22"/>
    <circle cx="148" cy="98" r="7" fill="#A6E8AF" opacity="0.65"/>
  `),
  "FRT-PAP": () => wrapCard("#FFF3E6", "#FFD7B0", "SOLO PAPAYA", `
    <ellipse cx="160" cy="126" rx="58" ry="44" transform="rotate(-18 160 126)" fill="#F28C28"/>
    <ellipse cx="164" cy="128" rx="44" ry="30" transform="rotate(-18 164 128)" fill="#FF6B35"/>
    <g fill="#2E2018">
      <circle cx="152" cy="124" r="4"/><circle cx="162" cy="120" r="4"/><circle cx="172" cy="124" r="4"/>
      <circle cx="156" cy="134" r="4"/><circle cx="166" cy="132" r="4"/><circle cx="176" cy="134" r="4"/>
    </g>
  `),
  "GRN-RCE": () => wrapCard("#F7F5EE", "#E6DFCE", "DINORADO RICE", `
    <path d="M96 126 C96 164 124 178 160 178 C196 178 224 164 224 126 Z" fill="#264638"/>
    <path d="M104 126 C112 90 136 78 160 78 C184 78 208 90 216 126 Z" fill="#FFFFFF" stroke="#E5DEC9" stroke-width="2"/>
    <g fill="#E5DEC9">
      <ellipse cx="136" cy="108" rx="5" ry="2.4" transform="rotate(-20 136 108)"/>
      <ellipse cx="160" cy="96" rx="5" ry="2.4" transform="rotate(15 160 96)"/>
      <ellipse cx="182" cy="110" rx="5" ry="2.4" transform="rotate(25 182 110)"/>
      <ellipse cx="150" cy="116" rx="5" ry="2.4" transform="rotate(-10 150 116)"/>
      <ellipse cx="172" cy="116" rx="5" ry="2.4" transform="rotate(10 172 116)"/>
    </g>
  `),
  "GRN-S25": () => wrapCard("#F5EFE4", "#E4D3B7", "25KG SACK", `
    <rect x="108" y="72" width="104" height="106" rx="18" fill="#D9B98B" stroke="#A67C46" stroke-width="3"/>
    <path d="M116 72 L132 56 L188 56 L204 72 Z" fill="#C49D67"/>
    <rect x="122" y="102" width="76" height="44" rx="8" fill="#264638"/>
    <text x="160" y="122" text-anchor="middle" font-family="system-ui,sans-serif" font-size="15" font-weight="800" fill="#FFFFFF">25 KG</text>
    <text x="160" y="138" text-anchor="middle" font-family="system-ui,sans-serif" font-size="10" font-weight="700" fill="#A9DFBF">DINORADO</text>
  `),
  "PLR-EGG": () => wrapCard("#FFF8EC", "#F6E2C0", "30s FARM TRAY", `
    <rect x="92" y="128" width="136" height="44" rx="10" fill="#C9A87C" stroke="#A48052" stroke-width="2"/>
    <ellipse cx="118" cy="116" rx="18" ry="24" fill="#F4D7B5" stroke="#D9B182" stroke-width="2"/>
    <ellipse cx="146" cy="112" rx="18" ry="24" fill="#FFF7EB" stroke="#E0C39E" stroke-width="2"/>
    <ellipse cx="174" cy="112" rx="18" ry="24" fill="#F2CEAA" stroke="#D1A677" stroke-width="2"/>
    <ellipse cx="202" cy="116" rx="18" ry="24" fill="#FFF5E6" stroke="#DFC09A" stroke-width="2"/>
  `),
  "PLR-CHK": () => wrapCard("#FFF5EB", "#FCDDC0", "DRESSED CHICKEN", `
    <path d="M104 134 C104 94 134 78 170 84 C202 89 218 112 214 142 C210 166 184 176 148 174 C118 172 104 156 104 134 Z" fill="#F5CBA7" stroke="#D49B6A" stroke-width="3"/>
    <ellipse cx="146" cy="114" rx="22" ry="12" transform="rotate(-14 146 114)" fill="#FDEBD0" opacity="0.8"/>
    <path d="M206 142 L226 154 C232 158 228 168 220 165 L198 156 Z" fill="#FFF7EB" stroke="#D49B6A" stroke-width="2"/>
  `),
  "ROT-KAM": () => wrapCard("#FFF2E8", "#F9D0B4", "SWEET POTATO", `
    <path d="M98 134 C106 94 154 78 214 96 C228 100 228 116 216 128 C186 158 134 172 104 152 C96 146 96 140 98 134 Z" fill="#D95D24"/>
    <ellipse cx="152" cy="116" rx="34" ry="14" transform="rotate(-12 152 116)" fill="#F28444" opacity="0.55"/>
  `),
  "ROT-POT": () => wrapCard("#FAF4E8", "#EADAC0", "BENGUET POTATO", `
    <ellipse cx="136" cy="134" rx="44" ry="32" transform="rotate(-12 136 134)" fill="#C9A26B" stroke="#A67F4B" stroke-width="2.5"/>
    <ellipse cx="190" cy="122" rx="38" ry="28" transform="rotate(14 190 122)" fill="#D9B47E" stroke="#B08952" stroke-width="2.5"/>
    <circle cx="122" cy="128" r="2.5" fill="#8C6839"/><circle cx="148" cy="142" r="2.5" fill="#8C6839"/><circle cx="196" cy="118" r="2.5" fill="#8C6839"/>
  `),
  "BND-SIN": () => wrapCard("#EAF8EE", "#C5ECD2", "SINIGANG PACK", `
    <rect x="102" y="76" width="116" height="96" rx="16" fill="#FFFFFF" stroke="#4A8B6E" stroke-width="3"/>
    <circle cx="134" cy="124" r="20" fill="#E6392E"/>
    <ellipse cx="176" cy="118" rx="18" ry="28" fill="#5CB85C"/>
    <ellipse cx="164" cy="146" rx="28" ry="12" fill="#8C52A3"/>
    <rect x="120" y="64" width="80" height="20" rx="8" fill="#264638"/>
    <text x="160" y="78" text-anchor="middle" font-family="system-ui,sans-serif" font-size="10" font-weight="800" fill="#FFFFFF">SINIGANG</text>
  `),
  "BND-FAM": () => wrapCard("#EBF7F0", "#C8E8D5", "HARVEST BASKET", `
    <path d="M98 118 L222 118 L206 172 C204 178 198 180 192 180 L128 180 C122 180 116 178 114 172 Z" fill="#C48F52" stroke="#8F622F" stroke-width="3"/>
    <circle cx="130" cy="108" r="20" fill="#E6392E"/>
    <circle cx="162" cy="102" r="24" fill="#4BA865"/>
    <circle cx="194" cy="108" r="20" fill="#F5B82E"/>
    <path d="M116 118 C116 70 204 70 204 118" stroke="#8F622F" stroke-width="6" fill="none"/>
  `),
  "MET-LMP": () => wrapCard("#FFF0F0", "#FAD2D2", "PORK LIEMPO", `
    <rect x="92" y="88" width="136" height="78" rx="20" fill="#C83E4D" stroke="#992332" stroke-width="3"/>
    <path d="M94 110 H226 M94 134 H226" stroke="#FCE8E8" stroke-width="10"/>
    <path d="M94 154 H226" stroke="#F7D6D6" stroke-width="6"/>
  `),
  "MET-KSM": () => wrapCard("#FFF1F2", "#F9D0D4", "PORK KASIM", `
    <path d="M104 132 C104 92 142 74 186 84 C216 90 226 122 214 150 C202 174 152 178 122 166 C108 160 104 148 104 132 Z" fill="#D94B5C" stroke="#A32939" stroke-width="3"/>
    <path d="M126 112 C152 106 174 126 196 116 M136 144 C162 138 184 152 200 142" stroke="#FCE6E8" stroke-width="5" fill="none" stroke-linecap="round"/>
  `),
  "MET-GNL": () => wrapCard("#FFF0F2", "#FAD4D8", "FRESH GINILING", `
    <rect x="96" y="86" width="128" height="84" rx="16" fill="#FFFFFF" stroke="#D96B78" stroke-width="3"/>
    <path d="M114 108 Q130 96 146 108 T178 108 T206 108 M112 126 Q130 114 148 126 T184 126 T208 126 M114 146 Q132 134 150 146 T186 146 T206 146" stroke="#D1495B" stroke-width="9" fill="none" stroke-linecap="round"/>
  `),
  "MET-BRS": () => wrapCard("#FFF6EE", "#FBE0CB", "CHICKEN BREAST", `
    <path d="M106 138 C104 102 138 78 184 84 C210 88 222 108 210 132 C194 162 144 174 116 158 C108 154 106 146 106 138 Z" fill="#F9C5B4" stroke="#DC9782" stroke-width="3"/>
    <path d="M132 118 C154 108 176 110 192 104" stroke="#FFF1EB" stroke-width="5" fill="none" stroke-linecap="round"/>
  `),
  "MET-BFP": () => wrapCard("#FDEEEF", "#F5C6CA", "BEEF BRISKET", `
    <path d="M94 114 C106 84 158 76 208 92 C226 98 228 134 214 156 C196 176 132 178 102 156 C90 146 88 128 94 114 Z" fill="#9E2A3B" stroke="#6E1423" stroke-width="3"/>
    <path d="M112 122 C142 110 176 134 208 118 M120 148 C150 138 178 156 204 144" stroke="#F7D8DC" stroke-width="5" fill="none" stroke-linecap="round"/>
  `),
  "MET-BFS": () => wrapCard("#FCECEE", "#F2C0C6", "BEEF BULALO", `
    <ellipse cx="160" cy="126" rx="64" ry="48" fill="#9A2637" stroke="#6B1320" stroke-width="3"/>
    <ellipse cx="160" cy="126" rx="22" ry="18" fill="#F8F1E5" stroke="#D9C7AE" stroke-width="3"/>
    <ellipse cx="160" cy="126" rx="10" ry="8" fill="#E39A7B"/>
    <path d="M114 114 C126 106 132 116 136 124 M186 116 C198 112 206 126 202 138" stroke="#F7D5DA" stroke-width="4" fill="none" stroke-linecap="round"/>
  `),
};

function categoryFallbackArt(product) {
  const cat = String(product.category || "").toLowerCase();
  const name = String(product.name || "").toLowerCase();
  if (cat.includes("meat") || name.includes("pork") || name.includes("beef")) return SKU_ART["MET-LMP"]();
  if (cat.includes("fruit") || name.includes("mango") || name.includes("banana")) return SKU_ART["FRT-MNG"]();
  if (cat.includes("rice") || cat.includes("grain")) return SKU_ART["GRN-RCE"]();
  if (cat.includes("poultry") || cat.includes("egg") || name.includes("chicken")) return SKU_ART["PLR-EGG"]();
  if (cat.includes("root") || name.includes("potato")) return SKU_ART["ROT-POT"]();
  if (cat.includes("bundle") || cat.includes("pack")) return SKU_ART["BND-FAM"]();
  return SKU_ART["VEG-CAB"]();
}

export function productArtUrl(product) {
  if (product && product.image_url) return product.image_url;
  const sku = String((product && product.sku) || "").toUpperCase();
  if (SKU_ART[sku]) {
    if (!ART_CACHE.has(sku)) ART_CACHE.set(sku, SKU_ART[sku]());
    return ART_CACHE.get(sku);
  }
  const key = `cat:${(product && product.category) || "default"}`;
  if (!ART_CACHE.has(key)) ART_CACHE.set(key, categoryFallbackArt(product || {}));
  return ART_CACHE.get(key);
}

export function categoryBadgeEmoji(category) {
  const c = String(category || "").toLowerCase();
  if (c === "all") return "🛒";
  if (c.includes("veg")) return "🥬";
  if (c.includes("fruit")) return "🥭";
  if (c.includes("meat")) return "🥩";
  if (c.includes("rice") || c.includes("grain")) return "🌾";
  if (c.includes("poultry") || c.includes("egg")) return "🥚";
  if (c.includes("root")) return "🥔";
  if (c.includes("bundle")) return "🧺";
  return "🌿";
}
