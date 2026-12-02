/* 文件类型图标（Windows 资源管理器风格，全部内联 SVG，零外链）。
 *
 * 为什么不用 XUI 的线性图标：网盘是「资源管理器」，用户靠颜色和轮廓在
 * 一屏几十行里快速认类型（黄色=文件夹、白页=文件、红=PDF、绿=表格…）。
 * 线性单色图标在列表里区分度太低，和 Windows 资源管理器的肌肉记忆也不一致。
 *
 * 约定：
 *   - viewBox 固定 32×32，由外层 .xd-ico 按像素尺寸渲染（列表 20 / 网格 48 / 预览 40）；
 *   - 不写 xmlns（inline SVG 不需要，而且 check-web 的外链门禁会把它当成外链）；
 *   - 颜色是图标自身语义（不跟随主题），浅色/深色主题下都成立。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  /* 通用白页 + 右上折角（Windows 11 的「文件」底版） */
  var PAGE =
    '<path d="M8.5 3h9.3L24.5 10v17a2 2 0 0 1-2 2h-14a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2z" ' +
    'fill="#FFFFFF" stroke="#B9C3D0" stroke-width="1.1" stroke-linejoin="round"/>' +
    '<path d="M17.8 3.2 24.4 10h-5.2a1.4 1.4 0 0 1-1.4-1.4z" ' +
    'fill="#E4EAF2" stroke="#B9C3D0" stroke-width="1.1" stroke-linejoin="round"/>';

  /* 文件夹底版：深色后片（标签）+ 亮色前片 */
  var FOLDER =
    '<path d="M3 10V8.6A2.6 2.6 0 0 1 5.6 6h6.3c.7 0 1.3.3 1.8.8L16.2 9h9.2A2.6 2.6 0 0 1 28 11.6V13H3z" ' +
    'fill="#DFA11C"/>' +
    '<path d="M3 12.6c0-.9.7-1.6 1.6-1.6h22.8c.9 0 1.6.7 1.6 1.6v12.8A2.6 2.6 0 0 1 26.4 28H5.6A2.6 2.6 0 0 1 3 25.4z" ' +
    'fill="#FFC83D"/>' +
    '<path d="M3 15.2h26v-2.6c0-.9-.7-1.6-1.6-1.6H4.6c-.9 0-1.6.7-1.6 1.6z" fill="#FFD45E"/>';

  /* 文件夹 + 蓝色「上一级」徽标 */
  var FOLDER_PARENT = FOLDER +
    '<circle cx="23.4" cy="23.4" r="6.4" fill="#2F7FE0" stroke="#FFFFFF" stroke-width="1.4"/>' +
    '<path d="M23.4 27.2v-6.4" fill="none" stroke="#FFFFFF" stroke-width="1.9" stroke-linecap="round"/>' +
    '<path d="M20.7 23.6 23.4 20.9l2.7 2.7" fill="none" stroke="#FFFFFF" stroke-width="1.9" ' +
    'stroke-linecap="round" stroke-linejoin="round"/>';

  var TEXTLINES =
    '<rect x="11" y="13.6" width="10" height="1.7" rx="0.85" fill="#8E99A8"/>' +
    '<rect x="11" y="17.4" width="10" height="1.7" rx="0.85" fill="#B9C2CF"/>' +
    '<rect x="11" y="21.2" width="6.6" height="1.7" rx="0.85" fill="#B9C2CF"/>';

  var SHAPES = {
    folder: FOLDER,
    folderParent: FOLDER_PARENT,

    /* 白页：未知类型 */
    file: PAGE + '<rect x="11" y="14" width="9" height="1.6" rx="0.8" fill="#C9D1DC"/>',

    fileText: PAGE + TEXTLINES,

    fileMarkdown: PAGE +
      '<rect x="10.4" y="13.4" width="11.2" height="6.2" rx="1.3" fill="#2B3440"/>' +
      '<text x="16" y="18.2" text-anchor="middle" font-family="Arial, sans-serif" ' +
      'font-size="4.6" font-weight="700" fill="#FFFFFF">MD</text>' +
      '<rect x="11" y="21.8" width="8" height="1.6" rx="0.8" fill="#C9D1DC"/>',

    fileCode: PAGE +
      '<path d="M13.2 13.8 9.6 17.6l3.6 3.8" fill="none" stroke="#2F6FEB" stroke-width="2.1" ' +
      'stroke-linecap="round" stroke-linejoin="round"/>' +
      '<path d="M18.8 13.8l3.6 3.8-3.6 3.8" fill="none" stroke="#2F6FEB" stroke-width="2.1" ' +
      'stroke-linecap="round" stroke-linejoin="round"/>' +
      '<path d="M17.2 12.6 14.6 22.8" fill="none" stroke="#F0A030" stroke-width="1.8" stroke-linecap="round"/>',

    fileImage: PAGE +
      '<rect x="10.4" y="13.4" width="11.2" height="9.2" rx="1.2" fill="#E8F1FC"/>' +
      '<circle cx="13.6" cy="16.6" r="1.3" fill="#F5B731"/>' +
      '<path d="M10.4 21.4 14.2 17.6l2.6 2.6 1.9-1.9 2.9 3.1z" fill="#69A85B"/>',

    fileVideo: PAGE +
      '<rect x="10.4" y="13.4" width="11.2" height="9.2" rx="1.2" fill="#20262E"/>' +
      '<path d="M14.6 15.6v4.8l4.4-2.4z" fill="#FFFFFF"/>',

    fileAudio: PAGE +
      '<circle cx="13.4" cy="21.2" r="1.9" fill="#8B5CF6"/>' +
      '<circle cx="19.4" cy="19.6" r="1.9" fill="#B08CFF"/>' +
      '<rect x="14.6" y="14.4" width="1.2" height="6.8" rx="0.6" fill="#8B5CF6"/>' +
      '<rect x="20.6" y="12.8" width="1.2" height="6.8" rx="0.6" fill="#B08CFF"/>' +
      '<path d="M14.6 14.4 21.8 12.6" fill="none" stroke="#8B5CF6" stroke-width="1.5"/>',

    filePdf: PAGE +
      '<rect x="10.4" y="13.4" width="11.2" height="6.4" rx="1.3" fill="#E0453C"/>' +
      '<text x="16" y="18.3" text-anchor="middle" font-family="Arial, sans-serif" ' +
      'font-size="4.6" font-weight="700" fill="#FFFFFF">PDF</text>' +
      '<rect x="11" y="21.8" width="8" height="1.6" rx="0.8" fill="#F0B4B0"/>',

    fileArchive: PAGE +
      '<rect x="13.6" y="12.6" width="4.8" height="1.9" rx="0.7" fill="#6B7684"/>' +
      '<rect x="13.6" y="15.6" width="4.8" height="1.9" rx="0.7" fill="#8E99A8"/>' +
      '<rect x="13.6" y="18.6" width="4.8" height="1.9" rx="0.7" fill="#6B7684"/>' +
      '<rect x="13.6" y="21.6" width="4.8" height="3.2" rx="0.9" fill="#8E99A8"/>',

    fileDoc: PAGE +
      '<rect x="10.4" y="13.4" width="11.2" height="4.4" rx="1.1" fill="#2F6FEB"/>' +
      '<rect x="11" y="19.4" width="10" height="1.7" rx="0.85" fill="#B9C2CF"/>' +
      '<rect x="11" y="23" width="6.4" height="1.7" rx="0.85" fill="#B9C2CF"/>',

    fileSheet: PAGE +
      '<rect x="10.4" y="13.4" width="11.2" height="9.2" rx="1.1" fill="#EDF7F0" ' +
      'stroke="#2E9E5B" stroke-width="1"/>' +
      '<path d="M10.4 17.4h11.2M10.4 21h11.2M14.6 13.4v9.2M18.2 13.4v9.2" ' +
      'fill="none" stroke="#2E9E5B" stroke-width="0.9"/>',

    fileSlide: PAGE +
      '<rect x="10.4" y="13.4" width="11.2" height="9.2" rx="1.1" fill="#FDF0E4"/>' +
      '<rect x="12" y="18.6" width="2.2" height="4" rx="0.5" fill="#E8833A"/>' +
      '<rect x="15.6" y="15.8" width="2.2" height="6.8" rx="0.5" fill="#F5A45B"/>' +
      '<rect x="19.2" y="17.4" width="2.2" height="5.2" rx="0.5" fill="#E8833A"/>'
  };

  /**
   * 返回图标 SVG 字符串。
   * @param {string} name fileicons 名称（folder / filePdf / ...）
   * @param {number} size 像素边长（默认 20）
   */
  function svg(name, size) {
    var px = Math.max(12, Number(size) || 20);
    var body = SHAPES[name] || SHAPES.file;
    return '<svg class="xd-ficon" width="' + px + '" height="' + px +
      '" viewBox="0 0 32 32" aria-hidden="true" focusable="false">' + body + "</svg>";
  }

  XD.fileicons = {
    svg: svg,
    shapes: SHAPES,
    has: function (name) { return Object.prototype.hasOwnProperty.call(SHAPES, name); }
  };
})(window);
