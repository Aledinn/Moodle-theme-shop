export const publicCatalogOnly = import.meta.env.VITE_PUBLIC_CATALOG_ONLY === "true";
export const showCommunity = !publicCatalogOnly || import.meta.env.VITE_PUBLIC_COMMUNITY === "true";
