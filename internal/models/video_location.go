package models

import "time"

// VideoLocation records where a video content entity appears on disk.
type VideoLocation struct {
	ID           int64     `json:"id" gorm:"primaryKey"`
	VideoID      int64     `json:"video_id" gorm:"index;index:idx_video_location_video_id_jav_id,priority:1;not null"`
	DirectoryID  int64     `json:"directory_id" gorm:"index;not null;uniqueIndex:idx_video_location_directory_path"`
	RelativePath string    `json:"relative_path" gorm:"not null;uniqueIndex:idx_video_location_directory_path;index:idx_video_location_visible_path,priority:2"`
	Filename     string    `json:"filename" gorm:"index;index:idx_video_location_visible_filename,priority:2,collate:NOCASE"`
	ModifiedAt   time.Time `json:"modified_at"`
	JavID        *int64    `json:"jav_id" gorm:"index;index:idx_video_location_video_id_jav_id,priority:2;index:idx_video_location_visible_path,priority:1;index:idx_video_location_visible_filename,priority:1"`
	Jav          *Jav      `json:"jav,omitempty" gorm:"-"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	// StrmTarget is the resolved playback target for .strm locations
	// (absolute local path or http(s) URL); empty for regular files.
	StrmTarget string `json:"strm_target,omitempty" gorm:"not null;default:''"`
	// StrmAvailable records whether the .strm target was reachable at the
	// latest scan. Regular files keep the default true.
	StrmAvailable bool `json:"strm_available" gorm:"not null;default:true"`
	// StrmScrapeFailed marks a .strm entry whose scrape failed; automatic
	// scans do not retry it until a manual scrape is requested.
	StrmScrapeFailed bool `json:"strm_scrape_failed" gorm:"not null;default:false"`
	// IsEmptyFolder marks a coded movie folder without any video/.strm file.
	// RelativePath then points at the folder itself; there is nothing to play
	// until a file is added and the directory is rescanned.
	IsEmptyFolder bool `json:"is_empty_folder,omitempty" gorm:"not null;default:false"`

	Video        Video     `json:"-" gorm:"foreignKey:VideoID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	DirectoryRef Directory `json:"directory,omitempty" gorm:"foreignKey:DirectoryID;references:ID;constraint:OnUpdate:CASCADE,OnDelete:RESTRICT"`
}
