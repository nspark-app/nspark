package runtime

import "encoding/base64"

// EntryInput 是随多入口打开交给插件的内容上下文；只在剪贴板内容匹配或
// 动态搜索结果进入页面时使用。
type EntryInput struct {
	Text     string
	ImagePNG []byte
	Files    []EntryInputFile
	// Dynamic 是用户在主搜索结果中选中的动态项；其他打开路径为 nil。
	Dynamic *DynamicSelection
}

// DynamicSelection 是 mainPush 结果选择后交给插件页面的只读载荷。
// 它不包含查询文本或其他插件的数据，插件只能回显宿主给出的值。
type DynamicSelection struct {
	RequestID string
	ItemID    string
	Title     string
	Subtitle  string
}

// EntryInputFile 是文件上下文中的一个文件或目录。
type EntryInputFile struct {
	Name      string
	Path      string
	Directory bool
}

type entryInputJSON struct {
	Text    string            `json:"text,omitempty"`
	Image   string            `json:"image,omitempty"`
	Files   []entryInputFile  `json:"files,omitempty"`
	Dynamic *entryDynamicJSON `json:"dynamic,omitempty"`
}

// entryDynamicJSON 是动态选择的只读 JSON 形态；字段名与查询事件保持独立。
type entryDynamicJSON struct {
	RequestID string `json:"requestId"`
	ItemID    string `json:"itemId,omitempty"`
	Title     string `json:"title"`
	Subtitle  string `json:"subtitle,omitempty"`
}

type entryInputFile struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Directory bool   `json:"directory,omitempty"`
}

// inputJSON 把输入转换为只读 JSON；图片以 Base64 传递，字节上限由剪贴板读取层控制。
func inputJSON(input *EntryInput) *entryInputJSON {
	if input == nil {
		return nil
	}
	files := make([]entryInputFile, len(input.Files))
	for i, file := range input.Files {
		files[i] = entryInputFile{Name: file.Name, Path: file.Path, Directory: file.Directory}
	}
	encoded := ""
	if len(input.ImagePNG) > 0 {
		encoded = base64.StdEncoding.EncodeToString(input.ImagePNG)
	}
	var dynamic *entryDynamicJSON
	if input.Dynamic != nil {
		dynamic = &entryDynamicJSON{
			RequestID: input.Dynamic.RequestID, ItemID: input.Dynamic.ItemID,
			Title: input.Dynamic.Title, Subtitle: input.Dynamic.Subtitle,
		}
	}

	return &entryInputJSON{Text: input.Text, Image: encoded, Files: files, Dynamic: dynamic}
}
