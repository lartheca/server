package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/lartheca/server/server-go/internal/config"
	"github.com/lartheca/server/server-go/internal/library"
	"github.com/lartheca/server/server-go/internal/store"
)

func libraryCommand(log *slog.Logger, args []string) error {
	if len(args)==0 {
		return errors.New("usage: lartheca library create|list|info|scan|enable|disable")
	}
	cfg,err:=config.FromEnv()
	if err!=nil{return err}
	timeout := 30*time.Second
	if args[0] == "scan" { timeout = 30*time.Minute }
	ctx,cancel:=context.WithTimeout(context.Background(),timeout)
	defer cancel()
	switch args[0] {
	case "create":
		flags:=flag.NewFlagSet("library create",flag.ContinueOnError)
		name:=flags.String("name","","library name")
		kind:=flags.String("type","","media type")
		path:=flags.String("path","","absolute container storage path")
		owner:=flags.String("owner","","existing administrator email")
		enabled:=flags.Bool("enabled",false,"enable library")
		if err:=flags.Parse(args[1:]);err!=nil{return err}
		if flags.NArg()!=0 || strings.TrimSpace(*name)=="" || len([]rune(*name))>64 || strings.IndexFunc(*name,unicode.IsControl)>=0 || *owner=="" || store.LibraryUniverse(*kind)=="" {
			return errors.New("invalid library options; name, type, path and owner are required")
		}
		base,err:=filepath.EvalSymlinks(cfg.MediaDir)
		if err!=nil{return errors.New("media root unavailable")}
		target,err:=filepath.EvalSymlinks(*path)
		if err!=nil || !filepath.IsAbs(*path) || target!=*path || filepath.Clean(*path)!=*path {
			return errors.New("path must be an existing canonical directory")
		}
		rel,err:=filepath.Rel(base,target)
		if err!=nil || rel=="." || !filepath.IsLocal(rel) {
			return errors.New("path must be below the configured media root")
		}
		info,err:=os.Stat(target)
		if err!=nil || !info.IsDir(){return errors.New("library directory unavailable")}
		db,err:=openDatabase(ctx,cfg,log)
		if err!=nil{return err}
		defer db.Close()
		item,err:=db.OperatorCreateLibrary(ctx,*owner,strings.TrimSpace(*name),*kind,target,*enabled)
		if err!=nil{return err}
		return json.NewEncoder(os.Stdout).Encode(item)
	case "list":
		if len(args)!=1{return errors.New("usage: lartheca library list")}
		db,err:=openDatabase(ctx,cfg,log)
		if err!=nil{return err}
		defer db.Close()
		items,err:=db.OperatorLibraries(ctx)
		if err!=nil{return err}
		enc:=json.NewEncoder(os.Stdout)
		enc.SetIndent("","  ")
		return enc.Encode(items)
	case "info", "scan":
		if len(args)!=2{return errors.New("usage: lartheca library info|scan ID")}
		// Local scans run offline to avoid racing the live API scanner.
		if args[0]=="scan" {
			if _,err:=os.Stat(cfg.APISocket); err==nil || !os.IsNotExist(err) {
				return errors.New("stop the API service before running an offline scan")
			}
		}
		db,err:=openDatabase(ctx,cfg,log)
		if err!=nil{return err}
		defer db.Close()
		items,err:=db.OperatorLibraries(ctx)
		if err!=nil{return err}
		for _,item:=range items {
			if item.ID!=args[1]{continue}
			if args[0]=="info"{return json.NewEncoder(os.Stdout).Encode(item)}
			if !item.Enabled || item.Restricted || item.Universe!="video" || (item.MediaType!="movies" && item.MediaType!="series") || len(item.Paths)==0 {
				return errors.New("library disabled or unsupported")
			}
			scanner:=library.Scanner{Store:db,Log:log}
			report,err:=scanner.Scan(ctx,library.Library{ID:item.ID,Universe:item.Universe,MediaType:item.MediaType,Paths:item.Paths,MediaRoot:cfg.MediaDir})
			if err!=nil{return err}
			return json.NewEncoder(os.Stdout).Encode(map[string]int{"added":report.Added,"updated":report.Updated,"unchanged":report.Unchanged,"missing":report.Missing,"skipped":report.Skipped,"errors":len(report.FileErrors)})
		}
		return store.ErrLibraryNotFound
	case "enable","disable":
		if len(args)!=2{return errors.New("usage: lartheca library enable|disable ID")}
		db,err:=openDatabase(ctx,cfg,log)
		if err!=nil{return err}
		defer db.Close()
		return db.OperatorSetLibraryEnabled(ctx,args[1],args[0]=="enable")
	default:
		return errors.New("usage: lartheca library create|list|info|scan|enable|disable")
	}
}
