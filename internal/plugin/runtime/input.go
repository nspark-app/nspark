package runtime

import "encoding/base64"

// EntryInput 是随多入口打开交给插件的内容上下文；只在剪贴板内容匹配时使用。
type EntryInput struct {
	Text     string
	ImagePNG []byte
	Files    []EntryInputFile
}

// EntryInputFile 是文件上下文中的一个文件或目录。
type EntryInputFile struct {
	Name      string
	Path      string
	Directory bool
}

type entryInputJSON struct {
	Text  string           `json:"text,omitempty"`
	Image string           `json:"image,omitempty"`
	Files []entryInputFile `json:"files,omitempty"`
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

	return &entryInputJSON{Text: input.Text, Image: encoded, Files: files}
}
